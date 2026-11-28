// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build wasip1

package plugin

import "unsafe"

// The WASM side of ABI v1: Pinion writes a request into the buffer from
// pinion_alloc and calls one export; the result packs ptr<<32 | len of the
// response, which stays referenced until the next call.

var (
	input  []byte
	output []byte
)

//go:wasmimport pinion log
func hostLog(level, ptr, n int32)

func logMessage(level int, msg string) {
	if msg == "" {
		return
	}
	b := []byte(msg)
	hostLog(int32(level), int32(uintptr(unsafe.Pointer(unsafe.SliceData(b)))), int32(len(b)))
}

//go:wasmexport pinion_alloc
func pinionAlloc(n int32) int32 {
	input = make([]byte, max(n, 1))
	return int32(uintptr(unsafe.Pointer(unsafe.SliceData(input))))
}

// request returns the bytes Pinion wrote into the buffer from pinion_alloc.
func request(ptr, n int32) []byte {
	if len(input) == 0 || ptr != int32(uintptr(unsafe.Pointer(unsafe.SliceData(input)))) || int(n) > len(input) {
		return nil // not our buffer: decode as an empty request
	}
	return input[:n]
}

func respond(b []byte) int64 {
	output = append(b[:len(b):len(b)], 0)[:len(b)] // never empty, so the pointer is valid
	return int64(uintptr(unsafe.Pointer(unsafe.SliceData(output))))<<32 | int64(len(b))
}

//go:wasmexport pinion_hook
func pinionHook(ptr, n int32) int64 { return respond(callWrite(request(ptr, n))) }

//go:wasmexport pinion_transform
func pinionTransform(ptr, n int32) int64 { return respond(callTransform(request(ptr, n))) }

//go:wasmexport pinion_event
func pinionEvent(ptr, n int32) int64 { return respond(callEvents(request(ptr, n))) }

// Main does nothing in a WASM plugin (the exports are the entry points).
func Main() {}
