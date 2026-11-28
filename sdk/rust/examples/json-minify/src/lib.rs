// SPDX-License-Identifier: MIT OR Apache-2.0

//! json-minify: a transform/v1 plugin that removes the whitespace of JSON
//! documents on download (`?x-pinion-transform=json-minify`).

use pinion_plugin::{TransformRequest, TransformResponse};

/// Removes whitespace outside strings and checks that brackets balance.
fn minify(input: &[u8]) -> Result<Vec<u8>, String> {
    let mut out = Vec::with_capacity(input.len());
    let mut stack = Vec::new();
    let (mut in_str, mut escaped) = (false, false);
    for &c in input {
        if in_str {
            out.push(c);
            if escaped {
                escaped = false;
            } else if c == b'\\' {
                escaped = true;
            } else if c == b'"' {
                in_str = false;
            }
            continue;
        }
        match c {
            b' ' | b'\n' | b'\r' | b'\t' => continue,
            b'"' => in_str = true,
            b'{' | b'[' => stack.push(c),
            b'}' | b']' => {
                let open = stack.pop().ok_or("unbalanced brackets")?;
                if (open == b'{') != (c == b'}') {
                    return Err("mismatched brackets".into());
                }
            }
            _ => {}
        }
        out.push(c);
    }
    if in_str || !stack.is_empty() {
        return Err("incomplete JSON document".into());
    }
    Ok(out)
}

fn transform(req: &TransformRequest) -> TransformResponse {
    match minify(&req.body) {
        Ok(b) => TransformResponse::body(b).with_content_type("application/json"),
        Err(e) => TransformResponse::error(format!("not JSON: {e}")),
    }
}

pinion_plugin::transform!(transform);

#[cfg(test)]
mod tests {
    #[test]
    fn minifies() {
        assert_eq!(super::minify(b"{ \"a\" : [1, 2 ],\n \"b\": \"x y\" }").unwrap(), b"{\"a\":[1,2],\"b\":\"x y\"}");
        assert!(super::minify(b"{ \"a\": [1 }").is_err());
    }
}
