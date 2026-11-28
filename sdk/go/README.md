# Pinion Go SDK

`github.com/paps-jp/pinion/sdk/go` — standard library only, Go 1.24+.

## Plugins (`plugin`)

Register handlers in `init` and call `plugin.Main()`; the same program builds as a WASM plugin or as a gRPC plugin.

```go
package main

import (
	"strings"

	"github.com/paps-jp/pinion/sdk/go/plugin"
)

func init() {
	plugin.HandleWrite(func(r *plugin.WriteRequest) *plugin.WriteResponse {
		if strings.HasSuffix(r.Key, ".exe") {
			return plugin.Deny("executables are not allowed")
		}
		return plugin.Allow()
	})
}

func main() { plugin.Main() }
```

```sh
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .   # runtime: wasm
go build -o plugin .                                                    # runtime: grpc
```

| Function | Extension point |
|---|---|
| `HandleWrite` | hook/v1 |
| `HandleTransform` | transform/v1 |
| `HandleEvents` | event-target/v1 |
| `HandleKMS` | kms/v1 (gRPC only) |
| `Logf` | the server log |

A panic in a handler becomes a denial (hook) or an error (transform, events) instead of crashing the plugin.

## Admin API (`admin`)

```go
c := admin.New("https://pinion.example.com:9000", accessKey, secretKey)
res, err := c.Search(ctx, "", "tag.project=x AND size>1GB", 100, "")
pending, err := c.Approvals(ctx, "pending")
```

`admin.Sign` signs any request with AWS Signature Version 4.
