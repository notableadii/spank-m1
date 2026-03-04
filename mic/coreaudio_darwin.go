//go:build darwin

// Package mic provides microphone-based impact detection via CoreAudio
// AudioQueue. It uses purego to call AudioToolbox functions without CGO,
// matching the project's existing style.
package mic

import (
	"fmt"
	"unsafe"

	"github.com/ebitengine/purego"
)

// AudioStreamBasicDescription describes the format of audio data.
// Must match the C struct layout exactly (packed, 40 bytes total).
type AudioStreamBasicDescription struct {
	SampleRate       float64
	FormatID         uint32
	FormatFlags      uint32
	BytesPerPacket   uint32
	FramesPerPacket  uint32
	BytesPerFrame    uint32
	ChannelsPerFrame uint32
	BitsPerChannel   uint32
	Reserved         uint32
}

// AudioQueue constants.
const (
	// kAudioFormatLinearPCM
	formatLinearPCM uint32 = 0x6C70636D // 'lpcm'

	// Format flags for 32-bit float, native-endian, packed.
	formatFlagFloat  uint32 = 1 << 0 // kAudioFormatFlagIsFloat
	formatFlagPacked uint32 = 1 << 3 // kAudioFormatFlagIsPacked

	// Buffer config.
	numBuffers   = 3   // Triple-buffer for smooth capture
	bufferFrames = 512 // ~11.6ms at 44100Hz
)

// Framework handle.
var audioToolbox uintptr

// Raw symbol addresses for AudioQueue functions.
var (
	symAudioQueueNewInput       uintptr
	symAudioQueueAllocateBuffer uintptr
	symAudioQueueEnqueueBuffer  uintptr
	symAudioQueueStart          uintptr
	symAudioQueueStop           uintptr
	symAudioQueueDispose        uintptr
)

func init() {
	var err error
	audioToolbox, err = purego.Dlopen(
		"/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox",
		purego.RTLD_LAZY,
	)
	if err != nil {
		panic(fmt.Sprintf("dlopen AudioToolbox: %v", err))
	}

	symAudioQueueNewInput, err = purego.Dlsym(audioToolbox, "AudioQueueNewInput")
	if err != nil {
		panic(fmt.Sprintf("dlsym AudioQueueNewInput: %v", err))
	}
	symAudioQueueAllocateBuffer, err = purego.Dlsym(audioToolbox, "AudioQueueAllocateBuffer")
	if err != nil {
		panic(fmt.Sprintf("dlsym AudioQueueAllocateBuffer: %v", err))
	}
	symAudioQueueEnqueueBuffer, err = purego.Dlsym(audioToolbox, "AudioQueueEnqueueBuffer")
	if err != nil {
		panic(fmt.Sprintf("dlsym AudioQueueEnqueueBuffer: %v", err))
	}
	symAudioQueueStart, err = purego.Dlsym(audioToolbox, "AudioQueueStart")
	if err != nil {
		panic(fmt.Sprintf("dlsym AudioQueueStart: %v", err))
	}
	symAudioQueueStop, err = purego.Dlsym(audioToolbox, "AudioQueueStop")
	if err != nil {
		panic(fmt.Sprintf("dlsym AudioQueueStop: %v", err))
	}
	symAudioQueueDispose, err = purego.Dlsym(audioToolbox, "AudioQueueDispose")
	if err != nil {
		panic(fmt.Sprintf("dlsym AudioQueueDispose: %v", err))
	}
}

// Wrappers using purego.SyscallN for precise control over argument passing.
// We use unsafe.Pointer for pointer arguments to ensure Go's compiler and GC
// track the pointers correctly across the function call boundary.

func audioQueueNewInput(format unsafe.Pointer, callback, userData, cfRunLoop, cfRunLoopMode uintptr, flags uint32, outAQ unsafe.Pointer) int32 {
	r1, _, _ := purego.SyscallN(symAudioQueueNewInput, uintptr(format), callback, userData, cfRunLoop, cfRunLoopMode, uintptr(flags), uintptr(outAQ))
	return int32(r1)
}

func audioQueueAllocateBuffer(aq uintptr, bufferByteSize uint32, outBuffer unsafe.Pointer) int32 {
	r1, _, _ := purego.SyscallN(symAudioQueueAllocateBuffer, aq, uintptr(bufferByteSize), uintptr(outBuffer))
	return int32(r1)
}

func audioQueueEnqueueBuffer(aq, buffer uintptr, numPacketDescs uint32, packetDescs unsafe.Pointer) int32 {
	r1, _, _ := purego.SyscallN(symAudioQueueEnqueueBuffer, aq, buffer, uintptr(numPacketDescs), uintptr(packetDescs))
	return int32(r1)
}

func audioQueueStart(aq, startTime uintptr) int32 {
	r1, _, _ := purego.SyscallN(symAudioQueueStart, aq, startTime)
	return int32(r1)
}

func audioQueueStop(aq uintptr, immediate bool) int32 {
	var imm uintptr
	if immediate {
		imm = 1
	}
	r1, _, _ := purego.SyscallN(symAudioQueueStop, aq, imm)
	return int32(r1)
}

func audioQueueDispose(aq uintptr, immediate bool) int32 {
	var imm uintptr
	if immediate {
		imm = 1
	}
	r1, _, _ := purego.SyscallN(symAudioQueueDispose, aq, imm)
	return int32(r1)
}

// AudioQueueBuffer mirrors the C struct AudioQueueBuffer.
// Layout: https://developer.apple.com/documentation/audiotoolbox/audioqueuebuffer
type AudioQueueBuffer struct {
	AudioDataBytesCapacity uint32
	_                      [4]byte // padding on 64-bit
	AudioData              uintptr
	AudioDataByteSize      uint32
	_                      [4]byte // padding
	UserData               uintptr
}

// bufferSamples extracts float32 samples from an AudioQueueBufferRef (pointer to AudioQueueBuffer).
func bufferSamples(bufPtr uintptr) []float32 {
	buf := (*AudioQueueBuffer)(unsafe.Pointer(bufPtr))
	if buf.AudioDataByteSize == 0 {
		return nil
	}
	n := buf.AudioDataByteSize / 4 // 4 bytes per float32
	return unsafe.Slice((*float32)(unsafe.Pointer(buf.AudioData)), n)
}
