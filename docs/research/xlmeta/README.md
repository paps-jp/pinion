# xl.meta research scripts

Black-box research material for [../minio-xlmeta-feasibility.md](../minio-xlmeta-feasibility.md).
Written only from observation of files produced by a running MinIO server and
the public msgpack specification. **Do not add anything derived from MinIO
source code here.**

| File | Purpose |
|---|---|
| `corpus/main.go.txt` | Writes a known corpus through the S3 API (minio-go) and prints the ground truth as JSON. Rename to `main.go` in a scratch module to run. |
| `xldump.py` | Dumps the msgpack structure of an `xl.meta` file. |
| `recover.py` | Reconstructs every object version from drive directories and compares it with the ground truth. |
| `rscheck/main.go.txt` | Checks that MinIO parity equals `klauspost/reedsolomon` defaults and rebuilds lost data shards. |

```sh
python recover.py truth.json /path/to/drive1 [/path/to/drive2 ...]   # drives in pool order
```
