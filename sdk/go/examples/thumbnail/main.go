// SPDX-License-Identifier: MIT OR Apache-2.0

// Command thumbnail is a transform/v1 plugin:
// GET ...?x-pinion-transform=thumbnail&x-pinion-param-width=128 returns a
// PNG thumbnail of a PNG, JPEG or GIF image (bilinear scaling).
package main

import (
	"bytes"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"strconv"

	"github.com/paps-jp/pinion/sdk/go/plugin"
)

// resize scales src to width w (keeping the aspect ratio) with bilinear
// interpolation.
func resize(src image.Image, w int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if w <= 0 || w > sw {
		w = sw
	}
	h := max(1, sh*w/sw)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	at := func(x, y int) [4]float64 {
		x, y = min(max(x, 0), sw-1), min(max(y, 0), sh-1)
		r, g, bl, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
		return [4]float64{float64(r), float64(g), float64(bl), float64(a)}
	}
	for y := 0; y < h; y++ {
		fy := (float64(y)+0.5)*float64(sh)/float64(h) - 0.5
		y0 := int(fy)
		if fy < 0 {
			y0 = -1
		}
		dy := fy - float64(y0)
		for x := 0; x < w; x++ {
			fx := (float64(x)+0.5)*float64(sw)/float64(w) - 0.5
			x0 := int(fx)
			if fx < 0 {
				x0 = -1
			}
			dx := fx - float64(x0)
			p00, p10, p01, p11 := at(x0, y0), at(x0+1, y0), at(x0, y0+1), at(x0+1, y0+1)
			var c [4]uint8
			for i := 0; i < 4; i++ {
				v := p00[i]*(1-dx)*(1-dy) + p10[i]*dx*(1-dy) + p01[i]*(1-dx)*dy + p11[i]*dx*dy
				c[i] = uint8(int(v+0.5) >> 8)
			}
			dst.SetRGBA(x, y, color.RGBA{c[0], c[1], c[2], c[3]})
		}
	}
	return dst
}

func init() {
	plugin.SetInfo("thumbnail", "1.0.0")
	plugin.HandleTransform(func(r *plugin.TransformRequest) *plugin.TransformResponse {
		img, _, err := image.Decode(bytes.NewReader(r.Body))
		if err != nil {
			return &plugin.TransformResponse{Error: "not a PNG, JPEG or GIF image: " + err.Error()}
		}
		width := 128
		if v, err := strconv.Atoi(r.Params["width"]); err == nil && v > 0 && v <= 4096 {
			width = v
		} else if v, err := strconv.Atoi(r.Config["width"]); err == nil && v > 0 {
			width = v
		}
		var out bytes.Buffer
		if err := png.Encode(&out, resize(img, width)); err != nil {
			return &plugin.TransformResponse{Error: err.Error()}
		}
		return &plugin.TransformResponse{Body: out.Bytes(), ContentType: "image/png"}
	})
}

func main() { plugin.Main() }
