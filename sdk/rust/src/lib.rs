// SPDX-License-Identifier: MIT OR Apache-2.0

//! Write [Pinion](https://github.com/paps-jp/pinion) WASM plugins in Rust
//! (contract v1, `docs/plugins/abi-v1.md`). No dependencies.
//!
//! ```ignore
//! use pinion_plugin::{WriteRequest, WriteResponse};
//!
//! fn decide(req: &WriteRequest) -> WriteResponse {
//!     if req.key.ends_with(".exe") {
//!         return WriteResponse::deny("executables are not allowed");
//!     }
//!     WriteResponse::allow()
//! }
//!
//! pinion_plugin::hook!(decide);
//! ```
//!
//! Build with `cargo build --release --target wasm32-wasip1` (crate type
//! `cdylib`) and point the manifest's `entry` at the `.wasm` file.

use std::collections::BTreeMap;

mod wire;

/// String maps (metadata, tags, config, params).
pub type Map = BTreeMap<String, String>;

/// A write that a `hook/v1` plugin allows or denies.
#[derive(Debug, Default, Clone, PartialEq)]
pub struct WriteRequest {
    /// PutObject, CopyObject or CreateMultipartUpload.
    pub operation: String,
    pub bucket: String,
    pub key: String,
    /// -1 when unknown (multipart).
    pub size: i64,
    pub content_type: String,
    /// `x-amz-meta-*` without the prefix.
    pub metadata: Map,
    pub tags: Map,
    /// Access key of the caller.
    pub principal: String,
    pub source_ip: String,
    /// The manifest's `config`.
    pub config: Map,
}

/// A hook's decision.
#[derive(Debug, Default, Clone, PartialEq)]
pub struct WriteResponse {
    pub allow: bool,
    /// Shown to the client when denied.
    pub reason: String,
}

impl WriteResponse {
    /// Lets the write through.
    pub fn allow() -> Self {
        WriteResponse { allow: true, reason: String::new() }
    }
    /// Denies the write with a reason.
    pub fn deny(reason: impl Into<String>) -> Self {
        WriteResponse { allow: false, reason: reason.into() }
    }
}

/// An object downloaded through a `transform/v1` plugin.
#[derive(Debug, Default, Clone, PartialEq)]
pub struct TransformRequest {
    pub bucket: String,
    pub key: String,
    pub content_type: String,
    pub metadata: Map,
    pub body: Vec<u8>,
    /// `x-pinion-param-*` query parameters.
    pub params: Map,
    pub config: Map,
    pub principal: String,
}

/// A transform's output.
#[derive(Debug, Default, Clone, PartialEq)]
pub struct TransformResponse {
    pub body: Vec<u8>,
    /// Empty keeps the original content type.
    pub content_type: String,
    /// Non-empty fails the GET.
    pub error: String,
}

impl TransformResponse {
    /// A new body (content type unchanged).
    pub fn body(body: impl Into<Vec<u8>>) -> Self {
        TransformResponse { body: body.into(), ..Default::default() }
    }
    /// Sets the content type.
    pub fn with_content_type(mut self, ct: impl Into<String>) -> Self {
        self.content_type = ct.into();
        self
    }
    /// Fails the GET with a message.
    pub fn error(msg: impl Into<String>) -> Self {
        TransformResponse { error: msg.into(), ..Default::default() }
    }
}

/// One bucket notification.
#[derive(Debug, Default, Clone, PartialEq)]
pub struct Event {
    pub name: String,
    pub bucket: String,
    pub key: String,
    pub size: i64,
    pub etag: String,
    pub time_unix_nano: i64,
    pub request_id: String,
    pub principal: String,
    pub version_id: String,
    pub source_ip: String,
}

/// Events delivered to an `event-target/v1` plugin.
#[derive(Debug, Default, Clone, PartialEq)]
pub struct EventRequest {
    pub events: Vec<Event>,
    pub config: Map,
}

/// The outcome of a delivery.
#[derive(Debug, Default, Clone, PartialEq)]
pub struct EventResponse {
    /// Non-empty retries the delivery.
    pub error: String,
}

impl EventResponse {
    /// The events were handled.
    pub fn ok() -> Self {
        EventResponse::default()
    }
    /// The delivery failed and will be retried.
    pub fn error(msg: impl Into<String>) -> Self {
        EventResponse { error: msg.into() }
    }
}

pub use wire::DecodeError;

impl WriteRequest {
    pub fn decode(b: &[u8]) -> Result<Self, DecodeError> {
        let mut r = WriteRequest::default();
        wire::decode(b, |f| {
            match f.num {
                1 => r.operation = f.string()?,
                2 => r.bucket = f.string()?,
                3 => r.key = f.string()?,
                4 => r.size = f.varint as i64,
                5 => r.content_type = f.string()?,
                6 => wire::map_entry(f.bytes, &mut r.metadata)?,
                7 => wire::map_entry(f.bytes, &mut r.tags)?,
                8 => r.principal = f.string()?,
                9 => r.source_ip = f.string()?,
                10 => wire::map_entry(f.bytes, &mut r.config)?,
                _ => {}
            }
            Ok(())
        })?;
        Ok(r)
    }
    pub fn encode(&self) -> Vec<u8> {
        let mut e = wire::Encoder::default();
        e.string(1, &self.operation);
        e.string(2, &self.bucket);
        e.string(3, &self.key);
        e.varint_field(4, self.size as u64);
        e.string(5, &self.content_type);
        e.map(6, &self.metadata);
        e.map(7, &self.tags);
        e.string(8, &self.principal);
        e.string(9, &self.source_ip);
        e.map(10, &self.config);
        e.buf
    }
}

impl WriteResponse {
    pub fn encode(&self) -> Vec<u8> {
        let mut e = wire::Encoder::default();
        if self.allow {
            e.varint_field(1, 1);
        }
        e.string(2, &self.reason);
        e.buf
    }
    pub fn decode(b: &[u8]) -> Result<Self, DecodeError> {
        let mut r = WriteResponse::default();
        wire::decode(b, |f| {
            match f.num {
                1 => r.allow = f.varint != 0,
                2 => r.reason = f.string()?,
                _ => {}
            }
            Ok(())
        })?;
        Ok(r)
    }
}

impl TransformRequest {
    pub fn decode(b: &[u8]) -> Result<Self, DecodeError> {
        let mut r = TransformRequest::default();
        wire::decode(b, |f| {
            match f.num {
                1 => r.bucket = f.string()?,
                2 => r.key = f.string()?,
                3 => r.content_type = f.string()?,
                4 => wire::map_entry(f.bytes, &mut r.metadata)?,
                5 => r.body = f.bytes.to_vec(),
                6 => wire::map_entry(f.bytes, &mut r.params)?,
                7 => wire::map_entry(f.bytes, &mut r.config)?,
                8 => r.principal = f.string()?,
                _ => {}
            }
            Ok(())
        })?;
        Ok(r)
    }
}

impl TransformResponse {
    pub fn encode(&self) -> Vec<u8> {
        let mut e = wire::Encoder::default();
        e.bytes(1, &self.body);
        e.string(2, &self.content_type);
        e.string(3, &self.error);
        e.buf
    }
}

impl EventRequest {
    pub fn decode(b: &[u8]) -> Result<Self, DecodeError> {
        let mut r = EventRequest::default();
        wire::decode(b, |f| {
            match f.num {
                1 => {
                    let mut ev = Event::default();
                    wire::decode(f.bytes, |g| {
                        match g.num {
                            1 => ev.name = g.string()?,
                            2 => ev.bucket = g.string()?,
                            3 => ev.key = g.string()?,
                            4 => ev.size = g.varint as i64,
                            5 => ev.etag = g.string()?,
                            6 => ev.time_unix_nano = g.varint as i64,
                            7 => ev.request_id = g.string()?,
                            8 => ev.principal = g.string()?,
                            9 => ev.version_id = g.string()?,
                            10 => ev.source_ip = g.string()?,
                            _ => {}
                        }
                        Ok(())
                    })?;
                    r.events.push(ev);
                }
                2 => wire::map_entry(f.bytes, &mut r.config)?,
                _ => {}
            }
            Ok(())
        })?;
        Ok(r)
    }
}

impl EventResponse {
    pub fn encode(&self) -> Vec<u8> {
        let mut e = wire::Encoder::default();
        e.string(1, &self.error);
        e.buf
    }
}

// ---------------------------------------------------------------- logging

/// Log levels for [`log`].
pub const DEBUG: i32 = 0;
pub const INFO: i32 = 1;
pub const WARN: i32 = 2;
pub const ERROR: i32 = 3;

#[cfg(target_arch = "wasm32")]
#[link(wasm_import_module = "pinion")]
extern "C" {
    #[link_name = "log"]
    fn pinion_log(level: i32, ptr: *const u8, len: usize);
}

/// Writes to the Pinion server log.
pub fn log(level: i32, msg: &str) {
    #[cfg(target_arch = "wasm32")]
    unsafe {
        pinion_log(level, msg.as_ptr(), msg.len());
    }
    #[cfg(not(target_arch = "wasm32"))]
    eprintln!("[{}] {}", level, msg);
}

// ---------------------------------------------------------------- ABI

static mut INPUT: Vec<u8> = Vec::new();
static mut OUTPUT: Vec<u8> = Vec::new();

/// Returns a buffer of `n` bytes for the next request (ABI v1).
#[no_mangle]
pub extern "C" fn pinion_alloc(n: i32) -> i32 {
    #[allow(static_mut_refs)]
    unsafe {
        INPUT = vec![0u8; n.max(1) as usize];
        INPUT.as_mut_ptr() as usize as i32
    }
}

#[doc(hidden)]
pub fn __input(ptr: i32, len: i32) -> &'static [u8] {
    #[allow(static_mut_refs)]
    unsafe {
        if INPUT.is_empty() || INPUT.as_ptr() as usize as i32 != ptr || len as usize > INPUT.len() {
            return &[];
        }
        &INPUT[..len as usize]
    }
}

#[doc(hidden)]
pub fn __output(b: Vec<u8>) -> i64 {
    #[allow(static_mut_refs)]
    unsafe {
        let len = b.len();
        OUTPUT = b;
        OUTPUT.push(0); // never empty, so the pointer is valid
        ((OUTPUT.as_ptr() as usize as i64) << 32) | len as i64
    }
}

#[doc(hidden)]
pub fn __run_hook(ptr: i32, len: i32, f: fn(&WriteRequest) -> WriteResponse) -> i64 {
    let res = match WriteRequest::decode(__input(ptr, len)) {
        Ok(req) => f(&req),
        Err(e) => WriteResponse::deny(format!("bad request: {e}")),
    };
    __output(res.encode())
}

#[doc(hidden)]
pub fn __run_transform(ptr: i32, len: i32, f: fn(&TransformRequest) -> TransformResponse) -> i64 {
    let res = match TransformRequest::decode(__input(ptr, len)) {
        Ok(req) => f(&req),
        Err(e) => TransformResponse::error(format!("bad request: {e}")),
    };
    __output(res.encode())
}

#[doc(hidden)]
pub fn __run_events(ptr: i32, len: i32, f: fn(&EventRequest) -> EventResponse) -> i64 {
    let res = match EventRequest::decode(__input(ptr, len)) {
        Ok(req) => f(&req),
        Err(e) => EventResponse::error(format!("bad request: {e}")),
    };
    __output(res.encode())
}

/// Exports a `hook/v1` handler: `fn(&WriteRequest) -> WriteResponse`.
#[macro_export]
macro_rules! hook {
    ($f:path) => {
        #[no_mangle]
        pub extern "C" fn pinion_hook(ptr: i32, len: i32) -> i64 {
            $crate::__run_hook(ptr, len, $f)
        }
    };
}

/// Exports a `transform/v1` handler: `fn(&TransformRequest) -> TransformResponse`.
#[macro_export]
macro_rules! transform {
    ($f:path) => {
        #[no_mangle]
        pub extern "C" fn pinion_transform(ptr: i32, len: i32) -> i64 {
            $crate::__run_transform(ptr, len, $f)
        }
    };
}

/// Exports an `event-target/v1` handler: `fn(&EventRequest) -> EventResponse`.
#[macro_export]
macro_rules! events {
    ($f:path) => {
        #[no_mangle]
        pub extern "C" fn pinion_event(ptr: i32, len: i32) -> i64 {
            $crate::__run_events(ptr, len, $f)
        }
    };
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn write_request_round_trip() {
        let mut r = WriteRequest { operation: "PutObject".into(), bucket: "b".into(), key: "k".into(), size: -1, ..Default::default() };
        r.config.insert("max".into(), "10".into());
        r.tags.insert("project".into(), "x".into());
        assert_eq!(WriteRequest::decode(&r.encode()).unwrap(), r);
    }

    #[test]
    fn truncated_messages_are_errors() {
        assert!(WriteRequest::decode(&[0x1a, 0x05, b'a']).is_err());
    }

    #[test]
    fn responses_encode() {
        let w = WriteResponse::deny("no");
        assert_eq!(WriteResponse::decode(&w.encode()).unwrap(), w);
        assert_eq!(TransformResponse::body(b"x".to_vec()).with_content_type("text/plain").encode(), vec![10, 1, b'x', 18, 10, b't', b'e', b'x', b't', b'/', b'p', b'l', b'a', b'i', b'n']);
    }
}
