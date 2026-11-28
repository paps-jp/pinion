// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

// The messages of proto/pinion/plugin/v1/plugin.proto.

// WriteRequest asks a hook/v1 plugin whether a write may proceed.
type WriteRequest struct {
	Operation   string            // PutObject, CopyObject, CreateMultipartUpload
	Bucket, Key string            //
	Size        int64             // -1 when unknown (multipart)
	ContentType string            //
	Metadata    map[string]string // x-amz-meta-* without the prefix
	Tags        map[string]string //
	Principal   string            // access key of the caller
	SourceIP    string            //
	Config      map[string]string // the manifest's config
}

// WriteResponse is a hook's decision.
type WriteResponse struct {
	Allow  bool
	Reason string // shown to the client when denied
}

// Allow returns an allowing decision.
func Allow() *WriteResponse { return &WriteResponse{Allow: true} }

// Deny returns a denying decision with a reason.
func Deny(reason string) *WriteResponse { return &WriteResponse{Reason: reason} }

// TransformRequest carries an object to a transform/v1 plugin.
type TransformRequest struct {
	Bucket, Key, ContentType string
	Metadata                 map[string]string
	Body                     []byte
	Params                   map[string]string // x-pinion-param-* query parameters
	Config                   map[string]string
	Principal                string
}

// TransformResponse is a transform's output.
type TransformResponse struct {
	Body        []byte
	ContentType string // empty keeps the original
	Error       string // non-empty fails the GET
}

// Event is one bucket notification.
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

// EventRequest delivers events to an event-target/v1 plugin.
type EventRequest struct {
	Events []Event
	Config map[string]string
}

// EventResponse reports a delivery (a non-empty Error retries it).
type EventResponse struct{ Error string }

// GenerateKeyRequest asks a kms/v1 plugin for a new key.
type GenerateKeyRequest struct {
	KeyID   string
	Context []byte
}

// GenerateKeyResponse is a new 32-byte key and its sealed form.
type GenerateKeyResponse struct{ Plaintext, Ciphertext []byte }

// DecryptRequest asks a kms/v1 plugin to open a sealed key.
type DecryptRequest struct {
	KeyID               string
	Ciphertext, Context []byte
}

// DecryptResponse is the opened key.
type DecryptResponse struct{ Plaintext []byte }

// InfoResponse describes a gRPC plugin.
type InfoResponse struct {
	Name, Version string
	APIs          []string
}

// Marshal encodes the message.
func (r *WriteRequest) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Operation)
	e.str(2, r.Bucket)
	e.str(3, r.Key)
	e.int(4, r.Size)
	e.str(5, r.ContentType)
	e.strMap(6, r.Metadata)
	e.strMap(7, r.Tags)
	e.str(8, r.Principal)
	e.str(9, r.SourceIP)
	e.strMap(10, r.Config)
	return e.b
}

// Unmarshal decodes the message.
func (r *WriteRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Operation = string(f.b)
		case 2:
			r.Bucket = string(f.b)
		case 3:
			r.Key = string(f.b)
		case 4:
			r.Size = int64(f.u)
		case 5:
			r.ContentType = string(f.b)
		case 6:
			return mapEntry(f.b, &r.Metadata)
		case 7:
			return mapEntry(f.b, &r.Tags)
		case 8:
			r.Principal = string(f.b)
		case 9:
			r.SourceIP = string(f.b)
		case 10:
			return mapEntry(f.b, &r.Config)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *WriteResponse) Marshal() []byte {
	e := &encoder{}
	e.bool(1, r.Allow)
	e.str(2, r.Reason)
	return e.b
}

// Unmarshal decodes the message.
func (r *WriteResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Allow = f.u != 0
		case 2:
			r.Reason = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *TransformRequest) Marshal() []byte {
	e := &encoder{b: make([]byte, 0, len(r.Body)+64)}
	e.str(1, r.Bucket)
	e.str(2, r.Key)
	e.str(3, r.ContentType)
	e.strMap(4, r.Metadata)
	e.bytes(5, r.Body)
	e.strMap(6, r.Params)
	e.strMap(7, r.Config)
	e.str(8, r.Principal)
	return e.b
}

// Unmarshal decodes the message.
func (r *TransformRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Bucket = string(f.b)
		case 2:
			r.Key = string(f.b)
		case 3:
			r.ContentType = string(f.b)
		case 4:
			return mapEntry(f.b, &r.Metadata)
		case 5:
			r.Body = clone(f.b)
		case 6:
			return mapEntry(f.b, &r.Params)
		case 7:
			return mapEntry(f.b, &r.Config)
		case 8:
			r.Principal = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *TransformResponse) Marshal() []byte {
	e := &encoder{b: make([]byte, 0, len(r.Body)+32)}
	e.bytes(1, r.Body)
	e.str(2, r.ContentType)
	e.str(3, r.Error)
	return e.b
}

// Unmarshal decodes the message.
func (r *TransformResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Body = clone(f.b)
		case 2:
			r.ContentType = string(f.b)
		case 3:
			r.Error = string(f.b)
		}
		return nil
	})
}

func (ev *Event) marshal(e *encoder) {
	e.str(1, ev.Name)
	e.str(2, ev.Bucket)
	e.str(3, ev.Key)
	e.int(4, ev.Size)
	e.str(5, ev.ETag)
	e.int(6, ev.TimeUnixNano)
	e.str(7, ev.RequestID)
	e.str(8, ev.Principal)
	e.str(9, ev.VersionID)
	e.str(10, ev.SourceIP)
}

func (ev *Event) unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			ev.Name = string(f.b)
		case 2:
			ev.Bucket = string(f.b)
		case 3:
			ev.Key = string(f.b)
		case 4:
			ev.Size = int64(f.u)
		case 5:
			ev.ETag = string(f.b)
		case 6:
			ev.TimeUnixNano = int64(f.u)
		case 7:
			ev.RequestID = string(f.b)
		case 8:
			ev.Principal = string(f.b)
		case 9:
			ev.VersionID = string(f.b)
		case 10:
			ev.SourceIP = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *EventRequest) Marshal() []byte {
	e := &encoder{}
	for i := range r.Events {
		e.msg(1, r.Events[i].marshal)
	}
	e.strMap(2, r.Config)
	return e.b
}

// Unmarshal decodes the message.
func (r *EventRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			var ev Event
			if err := ev.unmarshal(f.b); err != nil {
				return err
			}
			r.Events = append(r.Events, ev)
		case 2:
			return mapEntry(f.b, &r.Config)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *EventResponse) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Error)
	return e.b
}

// Unmarshal decodes the message.
func (r *EventResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		if f.num == 1 {
			r.Error = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *GenerateKeyRequest) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.KeyID)
	e.bytes(2, r.Context)
	return e.b
}

// Unmarshal decodes the message.
func (r *GenerateKeyRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.KeyID = string(f.b)
		case 2:
			r.Context = clone(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *GenerateKeyResponse) Marshal() []byte {
	e := &encoder{}
	e.bytes(1, r.Plaintext)
	e.bytes(2, r.Ciphertext)
	return e.b
}

// Unmarshal decodes the message.
func (r *GenerateKeyResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Plaintext = clone(f.b)
		case 2:
			r.Ciphertext = clone(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *DecryptRequest) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.KeyID)
	e.bytes(2, r.Ciphertext)
	e.bytes(3, r.Context)
	return e.b
}

// Unmarshal decodes the message.
func (r *DecryptRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.KeyID = string(f.b)
		case 2:
			r.Ciphertext = clone(f.b)
		case 3:
			r.Context = clone(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *DecryptResponse) Marshal() []byte {
	e := &encoder{}
	e.bytes(1, r.Plaintext)
	return e.b
}

// Unmarshal decodes the message.
func (r *DecryptResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		if f.num == 1 {
			r.Plaintext = clone(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *InfoResponse) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Name)
	e.str(2, r.Version)
	for _, a := range r.APIs {
		e.str(3, a)
	}
	return e.b
}

// Unmarshal decodes the message.
func (r *InfoResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Name = string(f.b)
		case 2:
			r.Version = string(f.b)
		case 3:
			r.APIs = append(r.APIs, string(f.b))
		}
		return nil
	})
}
