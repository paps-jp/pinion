# pinion-plugin (Rust)

Write Pinion WASM plugins in Rust. No dependencies.

```toml
[lib]
crate-type = ["cdylib"]

[dependencies]
pinion-plugin = { git = "https://github.com/paps-jp/pinion" }
```

```rust
use pinion_plugin::{WriteRequest, WriteResponse};

fn decide(req: &WriteRequest) -> WriteResponse {
    if req.key.ends_with(".exe") {
        return WriteResponse::deny("executables are not allowed");
    }
    WriteResponse::allow()
}

pinion_plugin::hook!(decide);
```

```sh
rustup target add wasm32-wasip1
cargo build --release --target wasm32-wasip1   # entry: target/wasm32-wasip1/release/<crate>.wasm
```

Macros: `hook!` (hook/v1), `transform!` (transform/v1), `events!` (event-target/v1). `pinion_plugin::log(INFO, "...")` writes to the server log. A panic aborts the call: the instance is replaced and the call fails (a `fail-closed` hook denies the write).
