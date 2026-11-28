// SPDX-License-Identifier: MIT OR Apache-2.0

// Package plugin writes Pinion plugins in Go (contract v1,
// docs/plugins/abi-v1.md). Register handlers in init and call Main from
// main; the same program then builds as
//
//   - a WASM plugin: GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
//   - a gRPC plugin: go build -o plugin .
//
// Example:
//
//	func init() {
//		plugin.HandleWrite(func(r *plugin.WriteRequest) *plugin.WriteResponse {
//			if strings.HasSuffix(r.Key, ".exe") {
//				return plugin.Deny("executables are not allowed")
//			}
//			return plugin.Allow()
//		})
//	}
//
//	func main() { plugin.Main() }
//
// The package has no dependencies besides the standard library.
package plugin

import "fmt"

// Handlers of the extension points.
var (
	writeHandler     func(*WriteRequest) *WriteResponse
	transformHandler func(*TransformRequest) *TransformResponse
	eventsHandler    func(*EventRequest) *EventResponse
	generateHandler  func(*GenerateKeyRequest) (*GenerateKeyResponse, error)
	decryptHandler   func(*DecryptRequest) (*DecryptResponse, error)
	info             = InfoResponse{Name: "plugin", Version: "0.0.0"}
)

// HandleWrite registers the hook/v1 handler.
func HandleWrite(f func(*WriteRequest) *WriteResponse) { writeHandler = f; addAPI("hook/v1") }

// HandleTransform registers the transform/v1 handler.
func HandleTransform(f func(*TransformRequest) *TransformResponse) {
	transformHandler = f
	addAPI("transform/v1")
}

// HandleEvents registers the event-target/v1 handler.
func HandleEvents(f func(*EventRequest) *EventResponse) { eventsHandler = f; addAPI("event-target/v1") }

// HandleKMS registers the kms/v1 handlers (gRPC plugins only).
func HandleKMS(generate func(*GenerateKeyRequest) (*GenerateKeyResponse, error), decrypt func(*DecryptRequest) (*DecryptResponse, error)) {
	generateHandler, decryptHandler = generate, decrypt
	addAPI("kms/v1")
}

// SetInfo sets the name and version a gRPC plugin reports.
func SetInfo(name, version string) { info.Name, info.Version = name, version }

func addAPI(a string) {
	for _, x := range info.APIs {
		if x == a {
			return
		}
	}
	info.APIs = append(info.APIs, a)
}

// Log levels.
const (
	LevelDebug = 0
	LevelInfo  = 1
	LevelWarn  = 2
	LevelError = 3
)

// Logf writes to the Pinion server log.
func Logf(level int, format string, args ...any) { logMessage(level, fmt.Sprintf(format, args...)) }

func callWrite(b []byte) []byte {
	var r WriteRequest
	if err := r.Unmarshal(b); err != nil {
		return Deny("bad request: " + err.Error()).Marshal()
	}
	if writeHandler == nil {
		return Deny("this plugin has no hook/v1 handler").Marshal()
	}
	res := safely(func() *WriteResponse { return writeHandler(&r) }, func(msg string) *WriteResponse { return Deny(msg) })
	return res.Marshal()
}

func callTransform(b []byte) []byte {
	var r TransformRequest
	if err := r.Unmarshal(b); err != nil {
		return (&TransformResponse{Error: "bad request: " + err.Error()}).Marshal()
	}
	if transformHandler == nil {
		return (&TransformResponse{Error: "this plugin has no transform/v1 handler"}).Marshal()
	}
	res := safely(func() *TransformResponse { return transformHandler(&r) }, func(msg string) *TransformResponse { return &TransformResponse{Error: msg} })
	return res.Marshal()
}

func callEvents(b []byte) []byte {
	var r EventRequest
	if err := r.Unmarshal(b); err != nil {
		return (&EventResponse{Error: "bad request: " + err.Error()}).Marshal()
	}
	if eventsHandler == nil {
		return (&EventResponse{Error: "this plugin has no event-target/v1 handler"}).Marshal()
	}
	res := safely(func() *EventResponse { return eventsHandler(&r) }, func(msg string) *EventResponse { return &EventResponse{Error: msg} })
	return res.Marshal()
}

// safely turns a panic of a handler into an error response.
func safely[T any](f func() *T, onPanic func(string) *T) (out *T) {
	defer func() {
		if p := recover(); p != nil {
			out = onPanic(fmt.Sprintf("plugin panic: %v", p))
		}
	}()
	out = f()
	if out == nil {
		var zero T
		out = &zero
	}
	return out
}
