// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/s3err"
)

const maxChunkLine = 4096

// chunkedReader decodes the aws-chunked content encoding used by
// STREAMING-* payloads, verifying chunk and trailer signatures when signed.
//
//	signed:   <hex-size>;chunk-signature=<sig>\r\n<data>\r\n ... 0;chunk-signature=<sig>\r\n[trailers]\r\n
//	unsigned: <hex-size>\r\n<data>\r\n ... 0\r\n[trailers]\r\n
//
// Signed trailers are "name:value\r\n" lines followed by
// "x-amz-trailer-signature:<sig>\r\n" (AWS SDKs); minio-go sends
// "name:value\n\r\n" before the signature line. Both are read.
type chunkedReader struct {
	br      *bufio.Reader
	signed  bool
	trailer bool
	key     []byte
	scope   string
	t       time.Time
	prevSig string

	inData    bool
	left      int64
	chunkSig  string
	chunkHash hash.Hash
	done      bool
	err       error
	trailers  map[string]string
}

// Trailers returns the parsed trailing headers (lowercase names). Only
// valid after the body has been read to EOF.
func (c *chunkedReader) Trailers() map[string]string { return c.trailers }

func (c *chunkedReader) fail(err error) (int, error) {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = s3err.IncompleteBody.WithMessage("The request body ended before the final aws-chunked chunk.")
	}
	c.err = err
	return 0, err
}

func (c *chunkedReader) readLine() (string, error) {
	line, err := c.br.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, bufio.ErrBufferFull) {
			return "", s3err.InvalidRequest.WithMessage("aws-chunked header line is too long.")
		}
		return "", err
	}
	if len(line) > maxChunkLine {
		return "", s3err.InvalidRequest.WithMessage("aws-chunked header line is too long.")
	}
	return strings.TrimRight(string(line), "\r\n"), nil
}

func (c *chunkedReader) chunkStringToSign(dataHash string) string {
	return "AWS4-HMAC-SHA256-PAYLOAD\n" + c.t.UTC().Format(TimeFormat) + "\n" + c.scope + "\n" +
		c.prevSig + "\n" + EmptySHA256 + "\n" + dataHash
}

func (c *chunkedReader) verifyChunk(dataHash string) error {
	if !c.signed {
		return nil
	}
	want := Sign(c.key, c.chunkStringToSign(dataHash))
	if !hmac.Equal([]byte(want), []byte(c.chunkSig)) {
		return s3err.SignatureDoesNotMatch.WithMessage("The chunk signature does not match the calculated signature.")
	}
	c.prevSig = c.chunkSig
	return nil
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	for {
		if c.done {
			return 0, io.EOF
		}
		if c.inData {
			if c.left > 0 {
				if int64(len(p)) > c.left {
					p = p[:c.left]
				}
				n, err := c.br.Read(p)
				if n > 0 {
					c.left -= int64(n)
					if c.signed {
						c.chunkHash.Write(p[:n])
					}
					return n, nil
				}
				if err != nil {
					return c.fail(err)
				}
				continue
			}
			// End of chunk data: expect CRLF, then verify the signature.
			var crlf [2]byte
			if _, err := io.ReadFull(c.br, crlf[:]); err != nil {
				return c.fail(err)
			}
			if crlf != [2]byte{'\r', '\n'} {
				return c.fail(s3err.IncompleteBody.WithMessage("aws-chunked data is not terminated by CRLF."))
			}
			if c.signed {
				if err := c.verifyChunk(hex.EncodeToString(c.chunkHash.Sum(nil))); err != nil {
					return c.fail(err)
				}
			}
			c.inData = false
			continue
		}
		line, err := c.readLine()
		if err != nil {
			return c.fail(err)
		}
		sizeStr, ext, _ := strings.Cut(line, ";")
		size, err := strconv.ParseInt(strings.TrimSpace(sizeStr), 16, 64)
		if err != nil || size < 0 {
			return c.fail(s3err.IncompleteBody.WithMessage("aws-chunked chunk size %q is not valid.", sizeStr))
		}
		c.chunkSig = ""
		for _, e := range strings.Split(ext, ";") {
			if k, v, ok := strings.Cut(e, "="); ok && strings.TrimSpace(k) == "chunk-signature" {
				c.chunkSig = strings.TrimSpace(v)
			}
		}
		if c.signed && c.chunkSig == "" {
			return c.fail(s3err.SignatureDoesNotMatch.WithMessage("A chunk is missing its chunk-signature."))
		}
		if size == 0 {
			if c.signed {
				if err := c.verifyChunk(EmptySHA256); err != nil {
					return c.fail(err)
				}
			}
			if err := c.readTrailers(); err != nil {
				return c.fail(err)
			}
			c.done = true
			return 0, io.EOF
		}
		c.inData, c.left = true, size
		if c.signed {
			c.chunkHash = sha256.New()
		}
	}
}

func (c *chunkedReader) readTrailers() error {
	c.trailers = map[string]string{}
	var canon bytes.Buffer
	trailerSig := ""
	for {
		line, err := c.readLine()
		if err != nil {
			if errors.Is(err, io.EOF) && !c.trailer {
				return nil // tolerate a missing final CRLF
			}
			if errors.Is(err, io.EOF) && c.signed && trailerSig == "" {
				break // no trailer signature: refused below
			}
			return err
		}
		if line == "" {
			// minio-go ends a trailing header with "\n\r\n", which reads as
			// an empty line before x-amz-trailer-signature. In a signed
			// stream the trailers end after the signature line.
			if c.signed && c.trailer && trailerSig == "" && len(c.trailers) > 0 {
				continue
			}
			break
		}
		name, val, ok := strings.Cut(line, ":")
		if !ok {
			return s3err.InvalidRequest.WithMessage("Malformed trailing header %q.", line)
		}
		name = strings.ToLower(strings.TrimSpace(name))
		val = strings.TrimSpace(val)
		if name == "x-amz-trailer-signature" {
			trailerSig = val
			continue
		}
		c.trailers[name] = val
		canon.WriteString(name + ":" + val + "\n")
	}
	if c.signed && c.trailer {
		sts := "AWS4-HMAC-SHA256-TRAILER\n" + c.t.UTC().Format(TimeFormat) + "\n" + c.scope + "\n" +
			c.prevSig + "\n" + HexSHA256(canon.Bytes())
		if !hmac.Equal([]byte(Sign(c.key, sts)), []byte(trailerSig)) {
			return s3err.SignatureDoesNotMatch.WithMessage("The trailer signature does not match the calculated signature.")
		}
	}
	return nil
}
