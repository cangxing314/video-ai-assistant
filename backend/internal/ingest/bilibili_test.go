package ingest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVideoLinkCanonicalizesPublicYouTubeLinks(t *testing.T) {
	for _, input := range []string{
		"https://youtu.be/dQw4w9WgXcQ?si=tracking", "https://www.youtube.com/watch?v=dQw4w9WgXcQ&list=removed",
		"https://m.youtube.com/shorts/dQw4w9WgXcQ",
	} {
		url, id, platform, err := videoLink(input)
		if err != nil || url != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" || id != "dQw4w9WgXcQ" || platform != "youtube" {
			t.Errorf("failed to normalize %q: %v", input, err)
		}
	}
	for _, input := range []string{
		"https://youtube.com:443/watch?v=dQw4w9WgXcQ", "https://youtube.com@localhost/watch?v=dQw4w9WgXcQ",
		"https://youtube.com.example.com/watch?v=dQw4w9WgXcQ", "https://youtube.com/playlist?list=playlist",
		"https://youtu.be/dQw4w9WgXcQ/extra", "https://www.youtube.com/watch?v=dQw4w9WgXcQ&v=x",
	} {
		if _, _, _, err := videoLink(input); err == nil {
			t.Errorf("accepted unsupported URL %q", input)
		}
	}
}

func TestBilibiliURLAcceptsOnlyCanonicalSingleVideo(t *testing.T) {
	got, id, err := bilibiliURL("http://bilibili.com/video/BV13x41117TL/?spm_id_from=333&p=002#timestamp")
	if err != nil || id != "BV13x41117TL" || got != "https://www.bilibili.com/video/BV13x41117TL?p=2" {
		t.Fatalf("URL was not normalized: %s %s %v", got, id, err)
	}
	for _, link := range []string{
		"https://b23.tv/short", "https://localhost/video/av123",
		"https://bilibili.com.example/video/av123", "https://bilibili.com:443/video/av123",
		"https://name@bilibili.com/video/av123", "https://www.bilibili.com/festival/title?bvid=BV13x41117TL",
		"https://www.bilibili.com/video/av123?p=1&p=2", "https://www.bilibili.com/video/av123?p=0",
		"https://www.bilibili.com/video/av123/%2E%2E", "--help",
	} {
		if _, _, err := bilibiliURL(link); err == nil {
			t.Errorf("accepted unsupported source %q", link)
		}
	}
}

func TestBilibiliDownloadErrorsHaveStableReasons(t *testing.T) {
	for _, fixture := range []struct {
		log  string
		code LinkFailure
	}{
		{"ERROR: Please log in to view this video", "LINK_LOGIN_REQUIRED"},
		{"ERROR: Unable to download webpage: HTTP Error 412", "LINK_ACCESS_RESTRICTED"},
		{"ERROR: Unable to download webpage: HTTP Error 404", "LINK_VIDEO_UNAVAILABLE"},
		{"ERROR: Unable to download webpage: connection reset", "LINK_NETWORK_ERROR"},
		{"Filesize is larger than max-filesize", "LINK_TOO_LARGE"},
		{"duration does not pass filter", "MEDIA_TOO_LONG"},
	} {
		if code := classifyDownload(t.Context(), nil, fixture.log); code != fixture.code {
			t.Errorf("%q classified as %s, want %s", fixture.log, code, fixture.code)
		}
	}
	past, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if classifyDownload(past, nil, "") != "LINK_TIMEOUT" ||
		classifyDownload(t.Context(), exec.ErrNotFound, "") != "LINK_DOWNLOADER_UNAVAILABLE" {
		t.Fatal("timeout or missing tool is masked by a generic download error")
	}
	log := &downloaderOutput{}
	for range 2 {
		payload := strings.Repeat("x", 16384)
		if n, err := log.Write([]byte(payload)); n != len(payload) || err != nil {
			t.Fatalf("bounded output stopped consuming process output: %d %v", n, err)
		}
	}
	if log.buffer.Len() != 8192 {
		t.Fatal("downloader output exceeded its in-memory limit")
	}
}

func TestLiveBilibiliMP4(t *testing.T) {
	binary, source := os.Getenv("BILIBILI_TEST_YTDLP_PATH"), os.Getenv("BILIBILI_TEST_URL")
	if binary == "" || source == "" {
		t.Skip("set BILIBILI_TEST_YTDLP_PATH and BILIBILI_TEST_URL for a live Bilibili import trial")
	}
	canonical, _, err := bilibiliURL(source)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), linkDownloadTimeout)
	defer cancel()
	path := filepath.Join(t.TempDir(), "bilibili.mp4")
	title, err := NewVideoLinkDownloader(binary, "ffmpeg").Download(ctx, canonical, path, 524288000, 1800000)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := probeVideo(ctx, "ffprobe", path)
	if err != nil || metadata.DurationMS < 1 {
		t.Fatalf("downloaded media was not a valid MP4: %v", err)
	}
	t.Logf("%q verified as MP4 (%d ms)", title, metadata.DurationMS)
}
