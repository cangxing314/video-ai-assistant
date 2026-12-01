package frames

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"math/bits"
)

const SelectionGenerator = "chapter-frames/v1"
const maxSampledChapters = 48

type ChapterWindow struct {
	ID             string
	StartMS, EndMS int64
}

type SelectedSample struct {
	ChapterID string
	Sample    *Sample
	Reason    string
}

type ChapterSelection struct {
	ChapterID string `json:"chapter_id"`
	Frame     *Frame `json:"frame,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type ChapterSelections struct {
	VersionID string             `json:"version_id"`
	Generator string             `json:"generator"`
	Items     []ChapterSelection `json:"items"`
}

type CaptureFunc func(context.Context, string, int64) (Sample, error)

// SelectChapterFrames samples inside each chapter. When the chapter count
// exceeds the budget, the sampled chapters cover the entire timeline.
func SelectChapterFrames(ctx context.Context, capture CaptureFunc, path string, windows []ChapterWindow, durationMS int64) ([]SelectedSample, error) {
	chosen := sampledChapters(len(windows))
	result := make([]SelectedSample, 0, len(windows))
	var previous []fingerprint
	for i, window := range windows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		selection := SelectedSample{ChapterID: window.ID, Reason: "sampling_limit"}
		if chosen[i] {
			var stamp fingerprint
			var err error
			selection, stamp, err = selectWithinChapter(ctx, capture, path, window, durationMS, previous)
			if err != nil {
				return nil, err
			}
			if selection.Sample != nil {
				previous = append(previous, stamp)
			}
		}
		result = append(result, selection)
	}
	return result, nil
}

func sampledChapters(count int) []bool {
	sampled := make([]bool, count)
	if count <= maxSampledChapters {
		for i := range sampled {
			sampled[i] = true
		}
		return sampled
	}
	for i := range maxSampledChapters {
		sampled[i*(count-1)/(maxSampledChapters-1)] = true
	}
	return sampled
}

func selectWithinChapter(ctx context.Context, capture CaptureFunc, path string, window ChapterWindow, durationMS int64, existing []fingerprint) (SelectedSample, fingerprint, error) {
	result := SelectedSample{ChapterID: window.ID, Reason: "no_frame"}
	var best fingerprint
	start, end := max(window.StartMS, 0), min(window.EndMS, durationMS)
	if start >= end || end > (1<<63-1)/1000 {
		return result, best, nil
	}
	length := end - start
	times := []int64{start + length/2, start + length/4, end - 1 - length/4}
	seen := make(map[int64]bool, len(times))
	for _, at := range times {
		if at < start || at >= end || seen[at] {
			continue
		}
		seen[at] = true
		sample, err := capture(ctx, path, at)
		if errors.Is(err, ErrNoFrame) {
			continue
		}
		if err != nil {
			return result, best, err
		}
		if sample.TimestampUS < start*1000 || sample.TimestampUS >= end*1000 {
			continue
		}
		stamp, err := describeFrame(sample.JPEG)
		if err != nil {
			return result, best, err
		}
		if duplicateFrame(stamp, existing) {
			if result.Sample == nil {
				result.Reason = "near_duplicate"
			}
			continue
		}
		if result.Sample == nil || stamp.detail > best.detail {
			result.Sample, result.Reason, best = &sample, "", stamp
		}
	}
	return result, best, nil
}

type fingerprint struct {
	edges        uint64
	mean, detail int
}

func describeFrame(data []byte) (fingerprint, error) {
	image, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return fingerprint{}, err
	}
	bounds := image.Bounds()
	var grid [8][9]int
	var result fingerprint
	for row := range grid {
		for col := range grid[row] {
			x := bounds.Min.X + (col*2+1)*bounds.Dx()/18
			y := bounds.Min.Y + (row*2+1)*bounds.Dy()/16
			r, g, b, _ := image.At(x, y).RGBA()
			grid[row][col] = int((299*r + 587*g + 114*b) / (1000 * 257))
			result.mean += grid[row][col]
		}
	}
	result.mean /= 72
	for row := range grid {
		for col := range grid[row] {
			value := grid[row][col]
			if col > 0 {
				delta := value - grid[row][col-1]
				if delta > 0 {
					result.edges |= uint64(1) << (row*8 + col - 1)
				}
				result.detail += max(delta, -delta)
			}
			if row > 0 {
				delta := value - grid[row-1][col]
				result.detail += max(delta, -delta)
			}
		}
	}
	return result, nil
}

func duplicateFrame(candidate fingerprint, chosen []fingerprint) bool {
	for _, prior := range chosen {
		delta := candidate.mean - prior.mean
		if bits.OnesCount64(candidate.edges^prior.edges) <= 4 && max(delta, -delta) <= 10 {
			return true
		}
	}
	return false
}
