// SPDX-License-Identifier: MIT OR Apache-2.0

//! A minimal protobuf codec (proto3 wire format).

use std::collections::BTreeMap;
use std::fmt;

/// A malformed protobuf message.
#[derive(Debug, Clone, PartialEq)]
pub struct DecodeError(pub &'static str);

impl fmt::Display for DecodeError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.0)
    }
}

impl std::error::Error for DecodeError {}

pub(crate) struct Field<'a> {
    pub num: u32,
    pub varint: u64,
    pub bytes: &'a [u8],
}

impl Field<'_> {
    pub fn string(&self) -> Result<String, DecodeError> {
        String::from_utf8(self.bytes.to_vec()).map_err(|_| DecodeError("invalid UTF-8 in a string field"))
    }
}

fn read_varint(b: &[u8], pos: &mut usize) -> Result<u64, DecodeError> {
    let mut v: u64 = 0;
    let mut shift = 0;
    loop {
        let c = *b.get(*pos).ok_or(DecodeError("truncated protobuf message"))?;
        *pos += 1;
        v |= ((c & 0x7f) as u64) << shift;
        if c & 0x80 == 0 {
            return Ok(v);
        }
        shift += 7;
        if shift > 63 {
            return Err(DecodeError("varint too long"));
        }
    }
}

pub(crate) fn decode<'a>(b: &'a [u8], mut f: impl FnMut(Field<'a>) -> Result<(), DecodeError>) -> Result<(), DecodeError> {
    let mut pos = 0;
    while pos < b.len() {
        let key = read_varint(b, &mut pos)?;
        let num = (key >> 3) as u32;
        let mut field = Field { num, varint: 0, bytes: &[] };
        match key & 7 {
            0 => field.varint = read_varint(b, &mut pos)?,
            1 => pos += 8,
            2 => {
                let l = read_varint(b, &mut pos)? as usize;
                let end = pos.checked_add(l).filter(|e| *e <= b.len()).ok_or(DecodeError("truncated protobuf message"))?;
                field.bytes = &b[pos..end];
                pos = end;
            }
            5 => pos += 4,
            _ => return Err(DecodeError("unsupported wire type")),
        }
        if pos > b.len() {
            return Err(DecodeError("truncated protobuf message"));
        }
        f(field)?;
    }
    Ok(())
}

pub(crate) fn map_entry(b: &[u8], m: &mut BTreeMap<String, String>) -> Result<(), DecodeError> {
    let (mut k, mut v) = (String::new(), String::new());
    decode(b, |f| {
        match f.num {
            1 => k = f.string()?,
            2 => v = f.string()?,
            _ => {}
        }
        Ok(())
    })?;
    m.insert(k, v);
    Ok(())
}

#[derive(Default)]
pub(crate) struct Encoder {
    pub buf: Vec<u8>,
}

impl Encoder {
    fn varint(&mut self, mut v: u64) {
        while v >= 0x80 {
            self.buf.push((v as u8) | 0x80);
            v >>= 7;
        }
        self.buf.push(v as u8);
    }
    fn tag(&mut self, num: u32, wt: u32) {
        self.varint(((num << 3) | wt) as u64);
    }
    pub fn varint_field(&mut self, num: u32, v: u64) {
        if v != 0 {
            self.tag(num, 0);
            self.varint(v);
        }
    }
    pub fn bytes(&mut self, num: u32, v: &[u8]) {
        if !v.is_empty() {
            self.tag(num, 2);
            self.varint(v.len() as u64);
            self.buf.extend_from_slice(v);
        }
    }
    pub fn string(&mut self, num: u32, v: &str) {
        self.bytes(num, v.as_bytes());
    }
    pub fn map(&mut self, num: u32, m: &BTreeMap<String, String>) {
        for (k, v) in m {
            let mut e = Encoder::default();
            e.string(1, k);
            e.string(2, v);
            self.tag(num, 2);
            self.varint(e.buf.len() as u64);
            self.buf.extend_from_slice(&e.buf);
        }
    }
}
