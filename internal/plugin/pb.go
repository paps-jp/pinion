// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"sort"

	"github.com/paps-jp/pinion/internal/proto"
)

// Messages of proto/pinion/plugin/v1/plugin.proto, encoded by hand.

// WriteRequest is hook/v1's input.
type WriteRequest struct {
	Operation, Bucket, Key string
	Size                   int64
	ContentType            string
	Metadata, Tags         map[string]string
	Principal, SourceIP    string
	Config                 map[string]string
}

// WriteResponse is hook/v1's output.
type WriteResponse struct {
	Allow  bool
	Reason string
}

// TransformRequest is transform/v1's input.
type TransformRequest struct {
	Bucket, Key, ContentType string
	Metadata                 map[string]string
	Body                     []byte
	Params, Config           map[string]string
	Principal                string
}

// TransformResponse is transform/v1's output.
type TransformResponse struct {
	Body        []byte
	ContentType string
	Error       string
}

// Event is one notification of event-target/v1.
type Event struct {
	Name, Bucket, Key string
	Size              int64
	ETag              string
	TimeUnixNano      int64
	RequestID         string
	Principal         string
	VersionID         string
	SourceIP          string
}

// EventRequest is event-target/v1's input.
type EventRequest struct {
	Events []Event
	Config map[string]string
}

// EventResponse is event-target/v1's output.
type EventResponse struct{ Error string }

// GenerateKeyRequest / Response and Decrypt* are kms/v1's messages.
type GenerateKeyRequest struct {
	KeyID   string
	Context []byte
}

// GenerateKeyResponse is a new data key.
type GenerateKeyResponse struct{ Plaintext, Ciphertext []byte }

// DecryptRequest asks to unseal a data key.
type DecryptRequest struct {
	KeyID               string
	Ciphertext, Context []byte
}

// DecryptResponse is an unsealed data key.
type DecryptResponse struct{ Plaintext []byte }

// InfoResponse describes a gRPC plugin.
type InfoResponse struct {
	Name, Version string
	APIs          []string
}

func putMap(e *proto.Encoder, num int, m map[string]string) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e.Message(num, func(x *proto.Encoder) {
			x.String(1, k)
			x.String(2, m[k])
		})
	}
}

// putBytesMap encodes a map<string, bytes> field.
func putBytesMap(e *proto.Encoder, num int, m map[string][]byte) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e.Message(num, func(x *proto.Encoder) {
			x.String(1, k)
			x.BytesField(2, m[k])
		})
	}
}

func getBytesMapEntry(b []byte, m *map[string][]byte) error {
	var k string
	var v []byte
	err := proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			k = f.String()
		case 2:
			v = cloneBytes(f.B)
		}
		return nil
	})
	if *m == nil {
		*m = map[string][]byte{}
	}
	(*m)[k] = v
	return err
}

func getMapEntry(b []byte, m *map[string]string) error {
	var k, v string
	err := proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			k = f.String()
		case 2:
			v = f.String()
		}
		return nil
	})
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[k] = v
	return err
}

func cloneBytes(b []byte) []byte { return append([]byte(nil), b...) }

// Marshal encodes the message.
func (r *WriteRequest) Marshal() []byte {
	e := proto.NewEncoder(128)
	e.String(1, r.Operation)
	e.String(2, r.Bucket)
	e.String(3, r.Key)
	e.Int64(4, r.Size)
	e.String(5, r.ContentType)
	putMap(e, 6, r.Metadata)
	putMap(e, 7, r.Tags)
	e.String(8, r.Principal)
	e.String(9, r.SourceIP)
	putMap(e, 10, r.Config)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *WriteRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Operation = f.String()
		case 2:
			r.Bucket = f.String()
		case 3:
			r.Key = f.String()
		case 4:
			r.Size = f.Int64()
		case 5:
			r.ContentType = f.String()
		case 6:
			return getMapEntry(f.B, &r.Metadata)
		case 7:
			return getMapEntry(f.B, &r.Tags)
		case 8:
			r.Principal = f.String()
		case 9:
			r.SourceIP = f.String()
		case 10:
			return getMapEntry(f.B, &r.Config)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *WriteResponse) Marshal() []byte {
	e := proto.NewEncoder(32)
	e.Bool(1, r.Allow)
	e.String(2, r.Reason)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *WriteResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Allow = f.Bool()
		case 2:
			r.Reason = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *TransformRequest) Marshal() []byte {
	e := proto.NewEncoder(len(r.Body) + 128)
	e.String(1, r.Bucket)
	e.String(2, r.Key)
	e.String(3, r.ContentType)
	putMap(e, 4, r.Metadata)
	e.BytesField(5, r.Body)
	putMap(e, 6, r.Params)
	putMap(e, 7, r.Config)
	e.String(8, r.Principal)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *TransformRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Bucket = f.String()
		case 2:
			r.Key = f.String()
		case 3:
			r.ContentType = f.String()
		case 4:
			return getMapEntry(f.B, &r.Metadata)
		case 5:
			r.Body = cloneBytes(f.B)
		case 6:
			return getMapEntry(f.B, &r.Params)
		case 7:
			return getMapEntry(f.B, &r.Config)
		case 8:
			r.Principal = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *TransformResponse) Marshal() []byte {
	e := proto.NewEncoder(len(r.Body) + 32)
	e.BytesField(1, r.Body)
	e.String(2, r.ContentType)
	e.String(3, r.Error)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *TransformResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Body = cloneBytes(f.B)
		case 2:
			r.ContentType = f.String()
		case 3:
			r.Error = f.String()
		}
		return nil
	})
}

func (ev *Event) marshal(e *proto.Encoder) {
	e.String(1, ev.Name)
	e.String(2, ev.Bucket)
	e.String(3, ev.Key)
	e.Int64(4, ev.Size)
	e.String(5, ev.ETag)
	e.Int64(6, ev.TimeUnixNano)
	e.String(7, ev.RequestID)
	e.String(8, ev.Principal)
	e.String(9, ev.VersionID)
	e.String(10, ev.SourceIP)
}

func (ev *Event) unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			ev.Name = f.String()
		case 2:
			ev.Bucket = f.String()
		case 3:
			ev.Key = f.String()
		case 4:
			ev.Size = f.Int64()
		case 5:
			ev.ETag = f.String()
		case 6:
			ev.TimeUnixNano = f.Int64()
		case 7:
			ev.RequestID = f.String()
		case 8:
			ev.Principal = f.String()
		case 9:
			ev.VersionID = f.String()
		case 10:
			ev.SourceIP = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *EventRequest) Marshal() []byte {
	e := proto.NewEncoder(256)
	for i := range r.Events {
		e.Message(1, r.Events[i].marshal)
	}
	putMap(e, 2, r.Config)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *EventRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			var ev Event
			if err := ev.unmarshal(f.B); err != nil {
				return err
			}
			r.Events = append(r.Events, ev)
		case 2:
			return getMapEntry(f.B, &r.Config)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *EventResponse) Marshal() []byte {
	e := proto.NewEncoder(16)
	e.String(1, r.Error)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *EventResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		if f.Num == 1 {
			r.Error = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *GenerateKeyRequest) Marshal() []byte {
	e := proto.NewEncoder(64)
	e.String(1, r.KeyID)
	e.BytesField(2, r.Context)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *GenerateKeyRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.KeyID = f.String()
		case 2:
			r.Context = cloneBytes(f.B)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *GenerateKeyResponse) Marshal() []byte {
	e := proto.NewEncoder(96)
	e.BytesField(1, r.Plaintext)
	e.BytesField(2, r.Ciphertext)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *GenerateKeyResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Plaintext = cloneBytes(f.B)
		case 2:
			r.Ciphertext = cloneBytes(f.B)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *DecryptRequest) Marshal() []byte {
	e := proto.NewEncoder(96)
	e.String(1, r.KeyID)
	e.BytesField(2, r.Ciphertext)
	e.BytesField(3, r.Context)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *DecryptRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.KeyID = f.String()
		case 2:
			r.Ciphertext = cloneBytes(f.B)
		case 3:
			r.Context = cloneBytes(f.B)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *DecryptResponse) Marshal() []byte {
	e := proto.NewEncoder(48)
	e.BytesField(1, r.Plaintext)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *DecryptResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		if f.Num == 1 {
			r.Plaintext = cloneBytes(f.B)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *InfoResponse) Marshal() []byte {
	e := proto.NewEncoder(64)
	e.String(1, r.Name)
	e.String(2, r.Version)
	for _, a := range r.APIs {
		e.String(3, a)
	}
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *InfoResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Name = f.String()
		case 2:
			r.Version = f.String()
		case 3:
			r.APIs = append(r.APIs, f.String())
		}
		return nil
	})
}
