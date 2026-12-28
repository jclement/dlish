// Making pictures smaller. A page of cards would otherwise load tens of megabytes of full-size artwork.
package api

import (
	"bytes"
	"image"
	_ "image/gif" // pictures come in these kinds; see pictureTypes
	"image/jpeg"
	_ "image/png"
	"slices"
	"strconv"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// maxPixels bounds the memory for one picture: 40 million take 160 MB.
	maxPixels      = 40_000_000
	shrinksAtOnce  = 2
	shrinkQuality  = 82
	worthShrinking = 1.2 // times the width asked for
)

// pictureWidths are the only ones made, so that nobody can fill a browser's cache or the processor.
var pictureWidths = []int{320, 640, 1280}

var shrinkPlaces = make(chan struct{}, shrinksAtOnce)

// shrink returns the picture as a JPEG of this width, or nil if the original should do.
func shrink(content []byte, width string) []byte {
	want, err := strconv.Atoi(width)
	if err != nil || !slices.Contains(pictureWidths, want) {
		return nil
	}
	size, _, err := image.DecodeConfig(bytes.NewReader(content))
	if err != nil || size.Height <= 0 || size.Width > maxPixels/size.Height || float64(size.Width) < float64(want)*worthShrinking {
		return nil
	}
	shrinkPlaces <- struct{}{}
	defer func() { <-shrinkPlaces }()
	picture, _, err := image.Decode(bytes.NewReader(content))
	if err != nil {
		return nil
	}
	smaller := image.NewRGBA(image.Rect(0, 0, want, max(1, size.Height*want/size.Width)))
	draw.ApproxBiLinear.Scale(smaller, smaller.Bounds(), picture, picture.Bounds(), draw.Src, nil)
	var out bytes.Buffer
	if jpeg.Encode(&out, smaller, &jpeg.Options{Quality: shrinkQuality}) != nil {
		return nil
	}
	return out.Bytes()
}
