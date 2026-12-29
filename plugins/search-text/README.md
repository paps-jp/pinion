# pinion-search-text

Pinion's bundled text search plugin (extension point `search/v1`, [docs/plugins/abi-v1.md](../../docs/plugins/abi-v1.md)). It indexes the contents of objects in the buckets where text search is enabled and answers the `text:` terms of `pinion search`. License: MIT OR Apache-2.0, like Pinion; the CID tables in `extract/cid` are made from Adobe's CMap resources (BSD-3-Clause, notice in `extract/cid/LICENSE-Adobe-cmap-resources.md`, shipped next to the plugin).

```sh
pinion search-text enable local/docs        # shows an estimate, then enables (--yes to skip the question)
pinion search-text status local             # progress per bucket
pinion search local/docs 'text:請求書 AND modified<30d'
pinion search-text skipped local/docs       # objects not indexed, and why
pinion search-text reindex local/docs       # drop and rebuild (--prefix P: send a prefix again)
pinion search-text disable local/docs       # stop and drop the index
pinion search-text enable local/crawl --bundles bundles.json   # JSON Lines, a document a line
pinion search-text count local/crawl 'text:請求書' --by day,group --tz Asia/Tokyo
pinion search-text count local/crawl --by group --from 2026-12-01 --to 2026-12-01 --dedupe   # one day, a page once
```

A bundles file names the objects holding many documents and the JSON members of a line:

```json
{"bundles": [{"match": "crawl/*.jsonl", "key": "url", "group": "site", "time": "fetched_at",
              "fields": {"title": "title", "heading": ["h1", "ld.name"], "description": "meta_description", "body": "text"},
              "attrs": ["lang", "status"]}]}
```

The Console has the same: "Search contents too" on the search pages, and a Text search section on the bucket page. Nothing is indexed until a bucket is enabled. The release archives and the image ship the executable next to `pinion` and the manifest in `plugins/search-text/`, which Pinion loads at start (`PINION_BUNDLED_PLUGINS=off` to not load it).

## Hot and cold buckets

Bundles that keep coming fill fast drives. With the features Pinion has, new bundles can live on a fast server (hot) for N days while a server with large, slower drives (cold) keeps them all. A Pinion server cannot pin a bucket to some of its drives, so hot and cold are two servers (on one machine, with their own drives and ports, if need be).

```sh
# cold: a bucket with the same bundle rules
pinion mb cold/crawl
pinion search-text enable cold/crawl --bundles bundles.json
# hot: versioning (replication needs it), the same rules, every new version copied to cold
pinion mb hot/crawl
pinion version enable hot/crawl
pinion search-text enable hot/crawl --bundles bundles.json
pinion replicate add hot/crawl --to cold/crawl        # without --delete-markers: a delete on hot stays on hot
pinion lifecycle set hot/crawl hot-lifecycle.xml       # below, N = 14
```

```xml
<LifecycleConfiguration><Rule><ID>hot</ID><Status>Enabled</Status><Filter><Prefix></Prefix></Filter>
  <Expiration><Days>14</Days></Expiration>
  <NoncurrentVersionExpiration><NoncurrentDays>1</NoncurrentDays></NoncurrentVersionExpiration>
</Rule><Rule><ID>markers</ID><Status>Enabled</Status><Filter><Prefix></Prefix></Filter>
  <Expiration><ExpiredObjectDeleteMarker>true</ExpiredObjectDeleteMarker></Expiration>
</Rule></LifecycleConfiguration>
```

- Expiring a bundle on hot puts a delete marker on it, which removes its documents from hot's index; the marker is not replicated (lifecycle markers never are), so cold keeps the bundle. Lifecycle keeps a version that a replication rule wants copied until it is (`PENDING` or `FAILED`; `pinion replicate status`), so a cold server that is down for days loses nothing.
- Cold holds every bundle once it is copied and indexed: search and count there. Search hot as well for the newest bundles, not yet on cold; a document found on both comes twice, once from each server (drop the second by its document key).
- A replica's modification time is the time it was copied: `modified<30d` differs between hot and cold, while relevance, `dedupe` and counts by day use the documents' own times.
- Searches read the index, not the objects: cold's `PINION_PLUGIN_DATA_DIR` can be on a fast drive while its objects are on slow ones.
- Hot's index shrinks with its bundles: a merged segment more than half of whose documents are gone is rewritten, and one with none left is deleted.

## How it works

- **Pinion sends the contents.** The plugin never reads objects and holds no credentials. Pinion queues every change of an enabled bucket and sends the object's current contents (or its removal); objects written before enabling come from a backfill whose cursor the plugin stores with its index. Objects skipped by an older version of the extractors are sent again when a newer version may read them.
- **Extraction** (`extract`): plain text (and CSV, logs), Markdown (front matter title and description, headings, image alt text), HTML and XML (title, headings, meta description, alt text; scripts and styles skipped), JSON and JSON Lines (string values; `title`, `name`, `description`, ... become fields), Office Open XML (docx, xlsx, pptx: properties, headings, slide titles, text, notes) and PDF (text layer: ToUnicode maps, CID fonts of the Adobe collections Japan1, GB1, CNS1 and Korea1, UTF-16 and simple encodings; a damaged cross-reference table is tolerated). UTF-8 only for text formats; encrypted, damaged and unsupported files are skipped with a reason shown by `skipped`.
- **Sandbox** (`sandbox`): Office and PDF files are read by a worker process (the plugin's own executable), one object at a time, with a 30 s time limit and a 1 GiB memory limit; a file that crashes, hangs or exhausts it is skipped as `extract-failed` and the next one gets a new worker.
- **Normalization and N-grams** (`ngram`): full-width ASCII, half-width katakana and voiced marks are folded (a subset of NFKC: the standard library has no NFKC), letters are lower-cased, katakana becomes hiragana and the long vowel mark ー is dropped (`ラメン` finds "ラーメン" and the other way round). Runs of CJK and other characters written without spaces give 2- and 3-character windows (white space, line ends and `・ - _ . / |` next to such a character are crossed, so `山田花子` finds "山田 花子" and the other way round; other punctuation such as `、。「」` is not, so `ラメン` does not find "ゴジラ、メンバー"); words of the other scripts give word and word-pair tokens. No dictionary.
- **Search**: a term needs the tokens that are not implied by others (a 3-character window implies its 2-character windows, a word pair its words). The rarest token is read first; for the others only the blocks that may hold a candidate are decompressed. Each candidate is then checked against its stored text: the term, with separators dropped except one space between two words, must appear as it is ("山田 花子" finds "山田花子"). The check also tells whether an occurrence cuts a word, and gives the snippet.
- **Relevance**: heavier field first (title, heading, description, image text, body), then a match that does not cut a word, then newer objects.
- **Bundles**: an object matching a bundle rule is read as JSON Lines; each line is a document with its own key, group, time, fields and attributes, indexed and checked on its own. A bundle may be compressed with gzip (one member, or a member a line as a writer appending lines makes it; told by its first bytes, whatever its Content-Type or extension, so match `crawl/*.jsonl.gz`): it is inflated a line at a time, at most 256 MiB inflated (a larger one is skipped, `too-large-inflated`) and 16 MiB a line (a longer line is skipped like a line that is not JSON); a damaged one is skipped (`extract-failed`). Checks and snippets use the text the index keeps, so the object is not read again. Results gather the matching documents under their object (ranked by its best document); of documents with the same key only the newest is kept (`dedupe`), and `per_group` bounds the documents of a group. An object's documents are replaced or removed together. `Count` counts documents by day (in a time zone) and group from the document table, reading N-grams only for a term; `dedupe` counts a document key once in each row.
- **Imported N-grams** (`.ngt`): documents tokenized elsewhere can be imported without their text: an object whose key ends in `.ngt` and that starts with `PNGT` holds them, and its documents are indexed as they are, next to the others (counted, found and shown as documents of a bundle; no checks against the text or snippets, since there is none). Its tokens follow rules of their own: text cut line by line; white space and `・ - _ . / |` dropped, any other character that is not a letter, digit or mark cutting runs; 2- and 3-character windows of a run that hold a character outside ASCII (numbered like the index's); runs of ASCII letters and digits as words, and two neighbouring words written together as a pair (`new york` is `newyork`), a word's token being its 8-byte BLAKE2b digest, big-endian, with the top bit set. A term is cut both ways and each kind of document is matched with its own tokens; a term of two words or more looks only for their pairs in imported documents. The object: `PNGT`, a version byte (1), then a zlib stream of documents, each a key, a group (strings: uvarint length and UTF-8), a time (varint, Unix seconds, 0 when unknown), attributes (a string: a JSON object, or empty), uvarint(number of tokens) and, for each token in increasing order, uvarint(the difference from the previous one, the first from 0), a field byte (0 body, 1 alt, 2 description, 3 heading, 4 title: the heaviest field the token appears in) and uvarint(count). At most 2^25 tokens and 256 MiB uncompressed per object (a few thousand documents an object is a good size); a damaged object is skipped (`extract-failed`).
- **Checks against the text** are the heavy part of a search or a count with `verify`. Only the candidates within the time range are checked; the checks take the bucket's lock a few hundred candidates at a time, so indexing goes on meanwhile, and a merge keeps the segments they read until they are done. At most two run at once, and one stops after 45 s with "checking the text took too long" (narrow the time range, or count without `verify`), below the 60 s call timeout. A search goes a page at a time: the documents holding the term come from the columns in memory, and only the objects of the page are checked, with the entries of the documents returned; a page ends after 15 s with the objects found so far (`truncated`). In relevance order the documents are taken by the best rank they can have (the field of their N-grams and a word boundary; imported documents rank exactly), checked as they are taken, and placed once none left can rank before them, so only those that may rank before the page are checked. The ranking is kept for the next pages under a `cursor`: they go on where the last one stopped, on the index as it was for the first page (no object repeated or skipped when the index changes in between). A cursor is dropped 2 minutes after its last page, and beyond 8 a bucket, and keeps the segments of its time open until then; an unknown cursor ranks again from `offset`. `per_group` needs every document, and reads and checks them all.
- **Index** (`index`): one directory per bucket under `PINION_PLUGIN_DATA_DIR/index`, with immutable segment files (`.ngp` version 4: the extracted text, document table with the documents of bundles (and whether their tokens were imported), token directory in groups of 4,096, rows in blocks of 65,536, all compressed with `compress/flate` and checked with CRC-32C; versions 1 to 3 stay readable) and a `manifest.json`. Each call writes a small segment; during the day, 16 segments of about the same size are merged into one, so a large segment is not rewritten each time small ones are; the segments of a day are merged into one once it is over, and the days of a month once it is over (a merge waits while the disk lacks room); a merged segment more than half of whose documents are gone (expired, say) is rewritten alone, and one with none left is deleted. Files are written under a temporary name, synced and renamed; a damaged segment, or an index made with other tokens (the manifest records their version), makes the bucket start over, and Pinion sends the objects again. `store_text: "false"` in the manifest's config keeps no text (smaller index, no checks or snippets).
- **Memory**: a segment's document table stays on disk and is read in chunks of 4,096 documents through a cache; memory holds, per document, its object, time, group and the hash of its key (about 25 bytes), so filtering by time, liveness and counting by day and group need no reads. A search reads the chunks of the documents it returns. A merge reads the entries it keeps through the cache and writes the merged table a chunk at a time, so its memory does not grow with the segments it merges.
- **Clusters**: one node, the metadata (Raft) leader, holds the index (`pinion search-text status` names it); the other nodes read the objects written through them, send their contents to it and pass it their searches and counts. A node that becomes the leader drops what it holds and indexes the enabled buckets again, unless it held the index last; a node that no longer holds it drops its copy. Rebuilding a large bucket takes as long as enabling it did. The keys of encrypted indexes travel between nodes inside the cluster's internal RPC, protected by its mutual TLS (a development cluster without TLS sends them in the clear).
- **Encrypted indexes**: for a bucket whose objects are encrypted by default, Pinion sends a key for its index with every call (kept in memory, never written). Every part of a segment and its footer are deflated and sealed with AES-256-GCM under a key of the segment (HKDF of the index key and a random salt in the header; the nonce is the offset of the part). The manifest stays plain (segment names, days, counts, the backfill cursor and a check value of the key); an index made with another key, or plain, is rebuilt.

## Development

```sh
cd plugins/search-text
go test ./...                       # includes comparisons with a naive full scan
go test -run '^$' -fuzz FuzzSegment -fuzztime 1m ./index
go test -run '^$' -fuzz FuzzPDF -fuzztime 1m ./extract
go test -run '^$' -fuzz FuzzReadBundle -fuzztime 1m ./extract
go test -race ./...                 # needs cgo (on Windows: in Docker)
go run ./extract/internal/gencid -o extract/cid DIR   # rebuild the CID tables from Adobe's Uni*-UTF32-H CMaps
```

The end-to-end test, `TestTextSearch` in `internal/s3`, builds the plugin and runs it under a real server; `TestSearchTextPlugin` in `internal/plugin` runs the search/v1 conformance checks.
