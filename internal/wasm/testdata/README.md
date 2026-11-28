# Test data

`spec.tar.gz` holds the WebAssembly core specification test suite
(<https://github.com/WebAssembly/spec>, tag `wg-2.0`, directory `test/core`),
converted to JSON commands and binary modules with `wast2json` (wabt 1.0.32 and
1.0.36). The test suite is licensed under the Apache License 2.0
(<https://github.com/WebAssembly/spec/blob/main/test/LICENSE>). Text-format
modules (`.wat`, used only by `assert_malformed` with text input) were removed.

Regenerate with Docker:

```sh
git clone --depth 1 --branch wg-2.0 https://github.com/WebAssembly/spec
cd spec/test/core && for f in *.wast; do n=${f%.wast}; mkdir -p out/$n; (cd out/$n && wast2json ../../$f -o $n.json); done
find out -name '*.wat' -delete && tar -czf spec.tar.gz -C out .
```
