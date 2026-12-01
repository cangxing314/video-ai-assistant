package frames

import (
	"errors"
	"strings"
	"testing"
)

func TestReadPositionUsesTicksAndDoesNotRoundFutureFrameBack(t *testing.T) {
	const stream = "#tb 0: 1/90000\n#media_type 0: video\n" +
		"0, 0, -15, 3000, 6, 0x00000000\n" +
		"0, 0, 120000, 3000, 6, 0x00000000\n" +
		"0, 0, 126000, 3000, 6, 0x00000000\n" +
		"0, 0, 126001, 3000, 6, 0x00000000\n"
	pts, timestamp, err := readPosition(strings.NewReader(stream), 1_400_000)
	if err != nil || pts != 126000 || timestamp != 1_400_000 {
		t.Fatalf("expected frame at the exact deadline, got %d %d %v", pts, timestamp, err)
	}
	pts, timestamp, err = readPosition(strings.NewReader(stream), 1_399_999)
	if err != nil || pts != 120000 || timestamp != 1_333_333 {
		t.Fatalf("expected previous frame before deadline, got %d %d %v", pts, timestamp, err)
	}
	if _, _, err := readPosition(strings.NewReader(stream), 1); !errors.Is(err, ErrNoFrame) {
		t.Fatalf("missing initial frames returned %v", err)
	}
}
