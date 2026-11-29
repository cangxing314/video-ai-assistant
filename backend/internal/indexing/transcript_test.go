package indexing

import "testing"

func TestSyntheticVector(t *testing.T) {
	// SHA-256("abc") 以 ba 78 16 bf 开头。
	want := [4]float32{0.45703125, -0.05859375, -0.82421875, 0.49609375}
	if got := syntheticVector("abc"); got != want {
		t.Fatalf("syntheticVector(abc) = %v, want %v", got, want)
	}
	if got := syntheticVector("另一条字幕"); got == want {
		t.Fatalf("different fixture text produced the same vector %v", got)
	}
}
