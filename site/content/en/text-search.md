---
title: Text search
description: Search the contents of objects (text, HTML, JSON, PDF, Office) and the documents of JSON Lines bundles with pinion search 'text:WORD', with the bundled plugin pinion-search-text.
---

Pinion can search the contents of objects, not only their keys and metadata. `pinion search local/docs 'text:請求書 AND modified<30d'` finds the objects whose text holds the word, combined freely with the [metadata conditions](/ai-agents/#metadata-search). Text search is turned on per bucket by an administrator; nothing is indexed before. This page covers enabling it, writing searches, bundles (files holding many documents, such as the pages a crawler collected), counting documents, and how text search behaves with encryption, clusters and slow drives.

## How it works

The work is done by `pinion-search-text`, a plugin shipped with Pinion: in the release archives next to `pinion`, and in the container image. Pinion starts it as a child process when the server starts. If it fails, searches with `text:` fail with `SearchUnavailable`; everything else keeps working.

- **Pinion sends the contents.** The plugin never reads your objects and holds no credentials. Pinion sends the contents of every new or changed object of an enabled bucket, and the removal of deleted ones. Objects written before you enabled the bucket are sent by a backfill.
- **No dictionary.** Japanese, Chinese and other text written without spaces is cut into 2- and 3-character windows, other languages into words. Any word can be found, including names and new terms.
- **Every match is checked against the text.** The index keeps the extracted text (up to 1 MiB per object), so a search never returns an object where the characters are only scattered, and results show the text around the match.
- **The index stays on the server**, under `.pinion.sys/plugin-data/search-text/` with Pinion's own system data. It is rebuilt from the objects when it is lost or damaged.

Set `PINION_BUNDLED_PLUGINS=off` to not load the plugin at all.

## Enable a bucket

```sh
pinion search-text enable local/docs
```

```text
docs: 12480 objects (3.1GiB); about 9800 look like text (1.4GiB).
The index will take about 1.2GiB of disk and 25 minutes to build (estimates).
Enable text search for docs? [y/N] y
Text search enabled for docs. Indexing runs in the background: pinion search-text status local/docs
Search with: pinion search local/docs 'text:WORD'
```

The estimate comes first; `--yes` skips the question. Indexing runs in the background, and searches find more objects as it goes.

```sh
pinion search-text status local          # every bucket: progress, objects indexed and skipped, index size
pinion search-text skipped local/docs    # objects not indexed, and why
pinion search-text reindex local/docs --yes            # drop the index and build it again
pinion search-text reindex local/docs --prefix inbox/  # send the objects under a prefix again
pinion search-text disable local/docs    # stop and drop the index
```

In the [Console](/console/), a bucket's page has a **Text search** section with the same actions, and the search pages have a **Search contents too** check box.

Only administrators may enable, disable and rebuild indexes (the permission `admin:TextIndex`).

## Search

```sh
pinion search local/docs 'text:請求書'
pinion search local/docs 'text:"quarterly report" AND type=application/pdf'
pinion search local 'text:見積書 modified<30d key^sales/'      # every bucket with text search
pinion search local/docs 'text:請求書' --sort key               # key order instead of relevance
```

```text
2026-11-28 09:12:40  182.4KiB  docs/2026/11/invoice-0412.pdf  (title, body)
    title: 11月分の[請求書]をお送りします
    body: 下記のとおり[請求書]を発行いたします。お支払い期限は
```

The words found are shown in brackets, in the field where they were found.

- `text:WORD` needs at least 2 letters or digits. Put words with spaces in quotes: `text:"new york"`.
- `text:` terms combine with every other condition (`AND`, `OR`, `NOT`, parentheses), as in the metadata search.
- Matching folds full-width and half-width characters, upper and lower case, and katakana and hiragana; the long vowel mark ー is ignored (`ラメン` finds "ラーメン"). Spaces and line ends between Japanese characters are ignored (`山田花子` finds "山田 花子").
- When every result must hold one `text:` term, results come in order of relevance: a match in the title first, then headings, description, image text and body; a match that does not cut a word before one that does; newer objects first. `--sort key` lists them by key, as other searches are (`text:A OR size>1GB`, say).
- A search returns only objects the caller may read (`s3:GetObject`, besides `s3:ListBucket`).
- Search words stay out of URLs and logs: the CLI, the Console and the MCP tool `search_objects` send `text:` queries in the body of `POST /pinion/admin/v1/search`. `GET /search` refuses them (`TextSearchNeedsPost`).

## What is indexed

| Kind | What is read |
|---|---|
| Plain text, CSV, logs | the text |
| Markdown | front matter title and description, headings, image alt text, text |
| HTML, XML | title, headings, meta description, alt text, text (scripts and styles are skipped) |
| JSON, JSON Lines | string values (`title`, `name`, `description` and similar become fields) |
| Word, Excel, PowerPoint (docx, xlsx, pptx) | properties, headings, slide titles, text, notes |
| PDF | the text layer, including the Japanese, Chinese and Korean CID fonts |

- Text formats must be UTF-8.
- Objects larger than 50 MiB are not sent.
- Office and PDF files are read by a separate worker process with a time limit (30 s) and a memory limit (1 GiB), so a broken or hostile file cannot take the plugin down.
- Encrypted files (password-protected PDF or Office), damaged files and other formats (images, archives) are skipped. `pinion search-text skipped` shows each with its reason.

## Bundles: many documents in one object

Some objects hold many documents: a crawler writes the pages it fetched, one JSON object a line, into one file an hour. Describe such objects in a bundles file, and each line becomes a document of its own, found, ranked and shown on its own.

```json
{"bundles": [{"match": "crawl/*.jsonl", "key": "url", "group": "site", "time": "fetched_at",
              "fields": {"title": "title", "heading": ["h1", "ld.name"], "description": "meta_description", "body": "text"},
              "attrs": ["lang", "status"]}]}
```

```sh
pinion search-text enable local/crawl --bundles bundles.json
```

| Member | Meaning |
|---|---|
| `match` | Keys of the bundle objects: `*` matches any run of characters (slashes too), `?` one character |
| `key` | The member that identifies the document (a URL, say) |
| `group` | Optional: the member of the document's group (a site, say), for `--per-group` and counts |
| `time` | Optional: the document's time (RFC 3339, or Unix seconds or milliseconds) |
| `fields` | The members of each field (`title`, `heading`, `description`, `alt`, `body`): one name, or a list whose texts follow each other; `a.b` names a nested member |
| `attrs` | Members returned with each document, not indexed |

Enabling again with another bundles file rebuilds the index.

Searching a bundle bucket returns the bundles that hold matching documents, each with its documents:

```sh
pinion search local/crawl 'text:請求書'                    # up to 10 documents of each bundle
pinion search local/crawl 'text:請求書' --per-object 100
pinion search local/crawl 'text:請求書' --per-group 3      # at most 3 documents of each site
pinion search local/crawl 'text:請求書' --all-documents    # every version of a document key
```

- Of documents with the same key, only the newest is returned, unless `--all-documents`.
- A bundle's documents are replaced together when the object is written again, and removed together when it is deleted.
- **Compressed bundles**: a bundle may be compressed with gzip, as one member or a member per line (as a writer that appends lines makes it). Pinion tells it by its first bytes, whatever its Content-Type, so write `"match": "crawl/*.jsonl.gz"`. A bundle may inflate to at most 256 MiB, and a line to at most 16 MiB.
- **Imported N-grams**: documents already cut into N-grams elsewhere can be imported without their text, as objects whose key ends in `.ngt`. They are found and counted like the other documents, but show no snippets. The format is described in the plugin's README (`plugins/search-text/README.md`).

## Count documents

```sh
pinion search-text count local/crawl 'text:請求書' --by day,group --tz Asia/Tokyo
pinion search-text count local/crawl --by group --from 2026-12-01 --to 2026-12-01 --dedupe
```

`count` counts documents (the lines of bundles, one per other object), optionally holding a `text:` term, by day in a time zone and by group, the largest counts first (up to 1,000 rows, `--limit`).

- `--from` and `--to` take a date (both days included) or an RFC 3339 time (`--to` excluded).
- `--dedupe` counts a document key once in each row.
- `--verify` checks every match against the text, as a search does. Without it, counts come from the index alone: fast, but a word whose characters are only scattered in a document may be counted.
- Counting needs `s3:ListBucket` and `s3:GetObject` on the whole bucket, with no Deny on a part of it, since counts tell about contents.

The MCP tool `count_documents` does the same for AI agents.

## Encrypted buckets

A bucket with default encryption (SSE-S3, or SSE-KMS with the built-in KMS) can have text search. Pinion decrypts the objects to send their contents, and the plugin encrypts the index with a key that Pinion derives for the bucket and sends with every call; the key is never written to disk. An index made before the bucket was encrypted, or with another key, is rebuilt.

## Clusters

On a [distributed deployment](/distributed/), one node holds the index: the metadata leader. Every node reads the objects written through it and sends their contents there, and passes its searches and counts there. `pinion search-text status` names the node.

When the leadership moves, the new leader builds the index again from the objects, unless it held it last. Searches are incomplete until it is done; a large bucket takes as long as enabling it did.

## Fast and slow drives

Text search keeps working when objects move to slower drives:

- With a [cold tier of pools](/distributed/#ssds-and-hdds-the-cold-tier), a lifecycle Transition to `COLD` moves old objects, with all their versions, to the HDDs. They stay in the index and are found as before; the move does not index them again.
- Searches read the index, not the objects, so they stay fast while the objects are on slow drives. The index stays with Pinion's system data.

## Admin API

All under `/pinion/admin/v1`, signed like any S3 request.

| Request | What it does |
|---|---|
| `GET /text-index` | Status of every bucket |
| `GET /text-index/BUCKET` | Status of a bucket |
| `PUT /text-index/BUCKET` | Enable (body: optional `{"bundles": [...]}`; `?dryRun=true` for the estimate only) |
| `DELETE /text-index/BUCKET` | Disable and drop the index |
| `GET /text-index/BUCKET/skipped` | Objects not indexed, with their reasons |
| `POST /text-index/BUCKET/reindex` | Rebuild, or send a prefix again |
| `POST /search` | Search (body: `{"bucket": "docs", "q": "text:WORD", "limit": 100}`) |
| `POST /search/count` | Count (body: `{"bucket": "crawl", "q": "text:WORD", "by": ["day", "group"], "tz": "Asia/Tokyo"}`) |

## Errors

| Error | Cause and fix |
|---|---|
| `TextSearchNotEnabled` | The bucket has no text search. An administrator enables it with `pinion search-text enable`. |
| `SearchUnavailable` | The plugin is not running. Check `pinion plugin status`, and that `PINION_BUNDLED_PLUGINS` is not `off`. |
| `TextSearchNeedsPost` | `text:` in `GET /search`. Send the query in the body of `POST /search`. |
| `InvalidQuery: a text: term needs at least 2 letters or digits` | Make the term longer. |
| "checking the text took too long" | A count with `--verify` over too many documents. Narrow the time range, or count without `--verify`. |
