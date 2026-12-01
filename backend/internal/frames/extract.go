package frames

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

var ErrNoFrame = errors.New("no video frame at this position")

const (
	MaxImageBytes = 2 << 20
	maxPixels     = 33554432
)

type Extractor struct{ binary string }

func NewExtractor(binary string) Extractor {
	if binary == "" {
		binary = "ffmpeg"
	}
	return Extractor{binary: binary}
}

type Sample struct {
	TimestampUS   int64
	Width, Height int
	JPEG          []byte
}

func (e Extractor) Capture(ctx context.Context, path string, atMS int64) (Sample, error) {
	if atMS < 0 || atMS > math.MaxInt64/1000-1 {
		return Sample{}, ErrNoFrame
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	input := []string{"-nostdin", "-hide_banner", "-v", "error", "-copyts", "-start_at_zero", "-noaccurate_seek",
		"-ss", ffmpegTime(atMS * 1000), "-threads", "2", "-filter_threads", "1", "-max_pixels", strconv.Itoa(maxPixels),
		"-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0", "-i", path, "-map", "0:V:0", "-an"}

	// Seek to the prior keyframe and read decoded presentation timestamps in
	// the source time base. The probe shrinks pixels before writing its records.
	probe := exec.CommandContext(ctx, e.binary, append(input,
		"-vf", "scale=2:2:flags=fast_bilinear", "-to", ffmpegTime(atMS*1000+1), "-fps_mode", "passthrough",
		"-enc_time_base", "filter", "-c:v", "rawvideo", "-threads:v", "1", "-f", "framecrc", "pipe:1")...)
	stream, err := probe.StdoutPipe()
	if err != nil {
		return Sample{}, err
	}
	if err := probe.Start(); err != nil {
		return Sample{}, err
	}
	pts, timestamp, scanErr := readPosition(stream, atMS*1000)
	_ = stream.Close()
	waitErr := probe.Wait()
	if ctx.Err() != nil {
		return Sample{}, ctx.Err()
	}
	if scanErr != nil && !errors.Is(scanErr, ErrNoFrame) {
		return Sample{}, scanErr
	}
	if waitErr != nil {
		return Sample{}, fmt.Errorf("probe video frame: %w", waitErr)
	}
	if scanErr != nil {
		return Sample{}, scanErr
	}

	// Reuse the same seek and select the original PTS exactly. This keeps
	// variable frame rates and sub-millisecond times independent of rounding.
	filter := fmt.Sprintf("select=eq(pts\\,%d),scale=w='min(1280,iw)':h='min(720,ih)':force_original_aspect_ratio=decrease", pts)
	image, err := exec.CommandContext(ctx, e.binary, append(input, "-vf", filter, "-frames:v", "1", "-fps_mode",
		"passthrough", "-c:v", "mjpeg", "-q:v", "4", "-threads:v", "1", "-f", "image2pipe", "pipe:1")...).Output()
	if ctx.Err() != nil {
		return Sample{}, ctx.Err()
	}
	if err != nil {
		return Sample{}, fmt.Errorf("encode video frame: %w", err)
	}
	if len(image) == 0 || len(image) > MaxImageBytes {
		return Sample{}, ErrNoFrame
	}
	dimensions, err := jpeg.DecodeConfig(bytes.NewReader(image))
	if err != nil {
		return Sample{}, fmt.Errorf("read extracted JPEG: %w", err)
	}
	return Sample{TimestampUS: timestamp, Width: dimensions.Width, Height: dimensions.Height, JPEG: image}, nil
}

func ffmpegTime(us int64) string {
	return fmt.Sprintf("%d.%06d", us/1_000_000, us%1_000_000)
}

func readPosition(r io.Reader, targetUS int64) (pts, timestamp int64, err error) {
	var microsPerTick float64
	found := false
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if base, ok := strings.CutPrefix(line, "#tb 0: "); ok {
			num, den, ok := strings.Cut(base, "/")
			n, e1 := strconv.ParseInt(num, 10, 32)
			d, e2 := strconv.ParseInt(den, 10, 32)
			if !ok || e1 != nil || e2 != nil || n < 1 || d < 1 {
				return 0, 0, errors.New("invalid frame time base")
			}
			microsPerTick = float64(n) * 1_000_000 / float64(d)
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.SplitN(line, ",", 4)
		if len(fields) != 4 || fields[0] != "0" || microsPerTick == 0 {
			return 0, 0, errors.New("invalid video frame record")
		}
		tick, err := strconv.ParseInt(strings.TrimSpace(fields[2]), 10, 64)
		if err != nil {
			return 0, 0, err
		}
		us := float64(tick) * microsPerTick
		if us >= 0 && us <= float64(targetUS)+1e-6 && (!found || tick > pts) {
			pts, timestamp, found = tick, int64(math.Round(us)), true
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, 0, err
	}
	if !found {
		return 0, 0, ErrNoFrame
	}
	return pts, timestamp, nil
}
