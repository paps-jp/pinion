// SPDX-License-Identifier: MIT OR Apache-2.0

//! content-type-guard: a hook/v1 plugin that only allows the content types
//! listed in `config.allowed` (comma-separated, `*` wildcards, e.g.
//! `image/*,application/pdf`).

use pinion_plugin::{WriteRequest, WriteResponse};

fn matches(pattern: &str, value: &str) -> bool {
    match pattern.strip_suffix('*') {
        Some(prefix) => value.starts_with(prefix),
        None => pattern == value,
    }
}

fn decide(req: &WriteRequest) -> WriteResponse {
    if req.operation == "CopyObject" {
        return WriteResponse::allow(); // the source was checked when it was written
    }
    let ct = req.content_type.split(';').next().unwrap_or("").trim().to_ascii_lowercase();
    let allowed = req.config.get("allowed").map(String::as_str).unwrap_or("*");
    if allowed.split(',').map(str::trim).any(|p| !p.is_empty() && matches(&p.to_ascii_lowercase(), &ct)) {
        return WriteResponse::allow();
    }
    pinion_plugin::log(pinion_plugin::INFO, &format!("denied {}/{} ({})", req.bucket, req.key, ct));
    WriteResponse::deny(format!("content type {:?} is not allowed here (allowed: {})", ct, allowed))
}

pinion_plugin::hook!(decide);
