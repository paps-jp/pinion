# pinion-search-text

Pinion's bundled text search plugin (extension point `search/v1`, [docs/plugins/abi-v1.md](../../docs/plugins/abi-v1.md)). It indexes the contents of objects in the buckets where text search is enabled and answers the `text:` terms of `pinion search`. License: MIT OR Apache-2.0, like Pinion.

```sh
pinion search-text enable local/docs        # shows an estimate, then enables (--yes to skip the question)
pinion search-text status local             # progress per bucket
pinion search local/docs 'text:請求書 AND modified<30d'
pinion search-text disable local/docs       # stops and drops the index
```

Nothing is indexed until a bucket is enabled. The release archives and the image ship the executable next to `pinion` and the manifest in `plugins/search-text/`, which Pinion loads at start (`PINION_BUNDLED_PLUGINS=off` to not load it).

## How it works

- **Pinion sends the contents.** The plugin never reads objects and holds no credentials. Pinion queues every change of an enabled bucket and sends the object's current contents (or its removal); objects written before enabling come from a backfill whose cursor the plugin stores with its index.
- **Extraction** (`extract`): plain text (and CSV, logs), Markdown (front matter title and description, headings, image alt text), HTML and XML (title, headings, meta description, alt text; scripts and styles skipped), JSON and JSON Lines (string values; `title`, `name`, `description`, ... become fields). UTF-8 only; other charsets and binary files are skipped with a reason shown by `status`.
- **Normalization and N-grams** (`ngram`): full-width ASCII, half-width katakana and voiced marks are folded (a subset of NFKC: the standard library has no NFKC), letters are lower-cased and katakana becomes hiragana. Runs of CJK and other characters written without spaces give 2- and 3-character windows; words of the other scripts give word and word-pair tokens. No dictionary.
- **Search**: a term needs the tokens that are not implied by others (a 3-character window implies its 2-character windows, a word pair its words), which gives the same answer with fewer lookups. The rarest token is read first; for the others only the blocks that may hold a candidate are decompressed. Pinion then keeps the candidates whose ETag is current and that the caller may read.
- **Index** (`index`): one directory per bucket under `PINION_PLUGIN_DATA_DIR/index`, with immutable segment files (`.ngp`: document table, token directory in groups of 4,096, rows in blocks of 65,536 compressed with `compress/flate`, CRC-32C on every part) and a `manifest.json`. Each call writes a small segment; the segments of a day are merged into one. Files are written under a temporary name, synced and renamed; a damaged segment makes the bucket start over, and Pinion sends the objects again.

Stage 1 does not check matches against the text (the N-grams of a long document can match a term whose characters are not next to each other), nor show the words around a match; that is stage 2.

## Development

```sh
cd plugins/search-text
go test ./...                       # includes a comparison with a naive full scan
go test -run '^$' -fuzz FuzzSegment -fuzztime 1m ./index
go test -race ./...                 # needs cgo (on Windows: in Docker)
```

The end-to-end test, `TestTextSearch` in `internal/s3`, builds the plugin and runs it under a real server.
