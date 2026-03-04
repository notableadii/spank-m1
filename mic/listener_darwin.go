//go:build darwin

package mic

import (
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Impact represents a detected impact event from the microphone.
type Impact struct {
	Time   time.Time
	Energy float64 // RMS energy of the impact
}

// Listener captures audio from the built-in microphone and detects impacts
// using energy-based analysis.
type Listener struct {
	sampleRate float64
	threshold  float64 // multiplier over background noise
	minEnergy  float64 // absolute minimum RMS to trigger

	impacts chan Impact

	mu      sync.Mutex
	aq      uintptr // AudioQueueRef
	running bool

	// Background noise tracking (exponential moving average).
	bgEnergy float64
	bgReady  bool
	bgCount  int
}

// callbackPtr is the purego callback registered with AudioQueue.
var callbackPtr uintptr

// globalListener is the active listener instance (only one supported).
var globalListener *Listener

// gcRoots prevents GC of objects needed by C callbacks.
var gcRoots []any

func init() {
	callbackPtr = purego.NewCallback(audioQueueInputCallback)
}

// audioQueueInputCallback is the raw C callback invoked by AudioQueue when a
// buffer is filled with mic data.
// Signature matches AudioQueueInputCallback:
//
//	void callback(void *inUserData, AudioQueueRef inAQ, AudioQueueBufferRef inBuffer,
//	              const AudioTimeStamp *inStartTime, UInt32 inNumberPacketDescriptions,
//	              const AudioStreamPacketDescription *inPacketDescs)
func audioQueueInputCallback(_ uintptr, aq uintptr, bufPtr uintptr, _ uintptr, _ uint32, _ uintptr) {
	l := globalListener
	if l == nil {
		return
	}

	samples := bufferSamples(bufPtr)
	if len(samples) > 0 {
		l.processBuffer(samples)
	}

	// Re-enqueue the buffer for continued recording.
	audioQueueEnqueueBuffer(aq, bufPtr, 0, nil)
}

// New creates a new microphone Listener.
func New(sampleRate, threshold float64) *Listener {
	if threshold <= 0 {
		threshold = 8.0
	}
	return &Listener{
		sampleRate: sampleRate,
		threshold:  threshold,
		minEnergy:  0.005,
		impacts:    make(chan Impact, 32),
	}
}

// Impacts returns a channel that receives detected impact events.
func (l *Listener) Impacts() <-chan Impact {
	return l.impacts
}

// Start begins microphone capture and impact detection.
func (l *Listener) Start() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.running {
		return fmt.Errorf("listener already running")
	}

	globalListener = l

	// 32-bit float, mono PCM.
	format := AudioStreamBasicDescription{
		SampleRate:       l.sampleRate,
		FormatID:         formatLinearPCM,
		FormatFlags:      formatFlagFloat | formatFlagPacked,
		BytesPerPacket:   4,
		FramesPerPacket:  1,
		BytesPerFrame:    4,
		ChannelsPerFrame: 1,
		BitsPerChannel:   32,
	}

	var aq uintptr
	status := audioQueueNewInput(
		unsafe.Pointer(&format),
		callbackPtr,
		0, 0, 0, 0,
		unsafe.Pointer(&aq),
	)
	if status != 0 {
		return fmt.Errorf("AudioQueueNewInput failed with status %d", status)
	}
	if aq == 0 {
		return fmt.Errorf("AudioQueueNewInput returned null queue (mic permission denied?)")
	}
	l.aq = aq

	// Allocate and enqueue buffers.
	bufSize := uint32(bufferFrames * 4)
	for range numBuffers {
		var buf uintptr
		status = audioQueueAllocateBuffer(aq, bufSize, unsafe.Pointer(&buf))
		if status != 0 {
			audioQueueDispose(aq, true)
			return fmt.Errorf("AudioQueueAllocateBuffer failed with status %d", status)
		}
		gcRoots = append(gcRoots, buf)

		status = audioQueueEnqueueBuffer(aq, buf, 0, nil)
		if status != 0 {
			audioQueueDispose(aq, true)
			return fmt.Errorf("AudioQueueEnqueueBuffer failed with status %d", status)
		}
	}

	// Start recording.
	status = audioQueueStart(aq, 0)
	if status != 0 {
		audioQueueDispose(aq, true)
		return fmt.Errorf("AudioQueueStart failed with status %d", status)
	}

	l.running = true

	// Keep a goroutine alive for the OS thread.
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		for {
			l.mu.Lock()
			r := l.running
			l.mu.Unlock()
			if !r {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()

	return nil
}

// Stop stops microphone capture.
func (l *Listener) Stop() {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.running {
		return
	}
	l.running = false
	audioQueueStop(l.aq, true)
	audioQueueDispose(l.aq, true)
	l.aq = 0
	globalListener = nil
}

// processBuffer analyzes a buffer of float32 audio samples for impacts.
func (l *Listener) processBuffer(samples []float32) {
	var sum float64
	for _, s := range samples {
		v := float64(s)
		sum += v * v
	}
	rms := math.Sqrt(sum / float64(len(samples)))

	// Bootstrap: collect buffers to establish baseline.
	if !l.bgReady {
		l.bgCount++
		if l.bgCount == 1 {
			l.bgEnergy = rms
		} else {
			l.bgEnergy = 0.9*l.bgEnergy + 0.1*rms
		}
		if l.bgCount > int(l.sampleRate/float64(bufferFrames)*0.5) {
			l.bgReady = true
		}
		return
	}

	// Check for impact.
	if rms > l.threshold*l.bgEnergy && rms > l.minEnergy {
		select {
		case l.impacts <- Impact{Time: time.Now(), Energy: rms}:
		default:
		}
		return
	}

	// Update background noise EMA.
	l.bgEnergy = 0.995*l.bgEnergy + 0.005*rms
}
