package frames

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestChapterSelectionSkipsDuplicatesAndOutOfWindowFrames(t *testing.T) {
	black, white := solidJPEG(t, 0), solidJPEG(t, 255)
	capture := func(_ context.Context, _ string, at int64) (Sample, error) {
		switch {
		case at < 20:
			return Sample{TimestampUS: at * 1000, JPEG: black}, nil
		case at < 30:
			return Sample{TimestampUS: 19000, JPEG: white}, nil
		default:
			return Sample{TimestampUS: at * 1000, JPEG: white}, nil
		}
	}
	windows := []ChapterWindow{
		{ID: "first", StartMS: 0, EndMS: 10},
		{ID: "duplicate", StartMS: 10, EndMS: 20},
		{ID: "out-of-window", StartMS: 20, EndMS: 30},
		{ID: "last", StartMS: 30, EndMS: 40},
	}
	items, err := SelectChapterFrames(t.Context(), capture, "fixture", windows, 40)
	if err != nil || len(items) != 4 || items[0].Sample == nil || items[3].Sample == nil ||
		items[1].Reason != "near_duplicate" || items[1].Sample != nil || items[2].Reason != "no_frame" {
		t.Fatalf("unexpected selected frames: %+v %v", items, err)
	}
}

func TestSampledChaptersIncludeBothEndsOfLongOutlines(t *testing.T) {
	chosen := sampledChapters(100)
	var total int
	for _, sample := range chosen {
		if sample {
			total++
		}
	}
	if total != maxSampledChapters || !chosen[0] || !chosen[99] {
		t.Fatalf("sampling budget missed the timeline: %+v", chosen)
	}
}

func solidJPEG(t *testing.T, brightness uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 18, 16))
	for y := range 16 {
		for x := range 18 {
			img.SetGray(x, y, color.Gray{Y: brightness})
		}
	}
	var data bytes.Buffer
	if err := jpeg.Encode(&data, img, nil); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
