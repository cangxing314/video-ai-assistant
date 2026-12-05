package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const linkDownloadTimeout = 90 * time.Second

// Include time to record or read the upload outcome after the download deadline.
const LinkImportRequestTimeout = linkDownloadTimeout + 10*time.Second

type LinkFailure string

func (e LinkFailure) Error() string { return string(e) }

type LinkDownloader interface {
	Download(ctx context.Context, source, target string, maxBytes, maxDurationMS int64) (title string, err error)
}

type ytDLP struct {
	binary string
	ffmpeg string
}

func NewVideoLinkDownloader(binary, ffmpeg string) LinkDownloader {
	if strings.TrimSpace(binary) == "" {
		return nil
	}
	return ytDLP{binary: strings.TrimSpace(binary), ffmpeg: ffmpeg}
}

var bilibiliPath = regexp.MustCompile(`^/video/(BV[a-zA-Z0-9]{10}|av[1-9][0-9]{0,18})/?$`)
var youtubeID = regexp.MustCompile(`^[a-zA-Z0-9_-]{11}$`)

func videoLink(input string) (canonical, title, platform string, err error) {
	input = strings.TrimSpace(input)
	u, err := url.Parse(input)
	if err != nil || len(input) > 2048 || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", "", InvalidInput("请输入 B 站或 YouTube 的公开单视频链接。")
	}
	switch strings.ToLower(u.Host) {
	case "www.bilibili.com", "bilibili.com":
		canonical, title, err = bilibiliURL(input)
		return canonical, title, "bilibili", err
	case "www.youtube.com", "youtube.com", "m.youtube.com", "youtu.be":
		query, queryErr := url.ParseQuery(u.RawQuery)
		if queryErr != nil || len(query["v"]) > 1 {
			return "", "", "", InvalidInput("YouTube 视频链接无效。")
		}
		var id string
		switch {
		case strings.EqualFold(u.Host, "youtu.be"):
			id = strings.TrimPrefix(u.EscapedPath(), "/")
		case u.Path == "/watch":
			id = query.Get("v")
		case strings.HasPrefix(u.EscapedPath(), "/shorts/"):
			id = strings.TrimPrefix(u.EscapedPath(), "/shorts/")
		}
		if !youtubeID.MatchString(id) {
			return "", "", "", InvalidInput("请输入 YouTube 的单个视频或 Shorts 链接。")
		}
		return "https://www.youtube.com/watch?v=" + id, id, "youtube", nil
	default:
		return "", "", "", InvalidInput("目前支持 B 站和 YouTube 的公开单视频链接。其他来源可上传本地文件。")
	}
}

func bilibiliURL(input string) (string, string, error) {
	input = strings.TrimSpace(input)
	u, err := url.Parse(input)
	if err != nil || len(input) > 2048 || (u.Scheme != "http" && u.Scheme != "https") ||
		(!strings.EqualFold(u.Host, "www.bilibili.com") && !strings.EqualFold(u.Host, "bilibili.com")) || u.User != nil {
		return "", "", InvalidInput("use a bilibili.com/video/ direct video link")
	}
	match := bilibiliPath.FindStringSubmatch(u.EscapedPath())
	if len(match) != 2 {
		return "", "", InvalidInput("use a Bilibili BV or av video link")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(query["p"]) > 1 {
		return "", "", InvalidInput("invalid Bilibili video page")
	}
	page := "1"
	if query.Has("p") {
		number, err := strconv.ParseUint(query.Get("p"), 10, 31)
		if err != nil || number == 0 {
			return "", "", InvalidInput("Bilibili video page must be a positive integer")
		}
		page = strconv.FormatUint(number, 10)
	}
	return "https://www.bilibili.com/video/" + match[1] + "?p=" + page, match[1], nil
}

func (d ytDLP) Download(ctx context.Context, source, target string, maxBytes, maxDurationMS int64) (string, error) {
	source, _, platform, err := videoLink(source)
	if err != nil {
		return "", err
	}
	args := []string{
		"--ignore-config", "--no-plugin-dirs", "--no-cache-dir", "--no-cookies", "--no-cookies-from-browser",
		"--use-extractors", "^" + platform + "$", "--no-playlist", "--playlist-items", "1",
		"--quiet", "--no-progress", "--socket-timeout", "10", "--retries", "0", "--fragment-retries", "0",
		"--max-filesize", strconv.FormatInt(maxBytes, 10),
		"--match-filters", fmt.Sprintf("duration <= %.3f", float64(maxDurationMS)/1000),
		"--format", "bv*[ext=mp4]+ba[ext=m4a]/b[ext=mp4]", "--merge-output-format", "mp4",
		"--print", "after_move:%(title)j", "--output", target,
	}
	ffmpeg, ffmpegErr := exec.LookPath(d.ffmpeg)
	if ffmpegErr == nil {
		args = append(args, "--ffmpeg-location", ffmpeg)
	}
	var runtimes []string
	if platform == "youtube" {
		if node, err := exec.LookPath("node"); err == nil {
			runtimes = []string{"--js-runtimes", "node:" + node}
		}
	}
	args = append(args, runtimes...)
	closed, stop := context.WithCancel(ctx)
	captions := make(chan string, 1)
	dir, dirErr := os.MkdirTemp(filepath.Dir(target), "captions-")
	if dirErr == nil {
		defer os.RemoveAll(dir)
	}
	if ffmpegErr == nil && dirErr == nil {
		go func() {
			defer close(captions)
			captions <- d.downloadCaptions(closed, source, platform, dir, runtimes)
		}()
	} else {
		close(captions)
	}
	defer func() {
		stop()
		for range captions {
		}
	}()
	command := exec.CommandContext(ctx, d.binary, append(args, "--", source)...)
	command.WaitDelay = 2 * time.Second
	var stdout, stderr downloaderOutput
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	if err != nil {
		return "", classifyDownload(ctx, err, stderr.buffer.String())
	}
	var title string
	if json.Unmarshal(bytes.TrimSpace(stdout.buffer.Bytes()), &title) != nil {
		return "", classifyDownload(ctx, nil, stderr.buffer.String())
	}
	if caption := <-captions; caption != "" {
		attachPlatformSubtitle(ctx, ffmpeg, target, caption, maxBytes)
	}
	return title, nil
}

// Bound subprocess output. Only classified errors leave the server.
type downloaderOutput struct{ buffer bytes.Buffer }

func (b *downloaderOutput) Write(data []byte) (int, error) {
	room := min(len(data), 8192-b.buffer.Len())
	_, _ = b.buffer.Write(data[:room])
	return len(data), nil
}

func classifyDownload(ctx context.Context, err error, log string) LinkFailure {
	message := strings.ToLower(log)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "LINK_TIMEOUT"
	case ctx.Err() != nil:
		return "LINK_INTERRUPTED"
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return "LINK_DOWNLOADER_UNAVAILABLE"
	case includes(message, "log in", "login", "sign in", "members only", "premium", "登录", "会员"):
		return "LINK_LOGIN_REQUIRED"
	case includes(message, "not available in your region", "geo restricted", "geo-restricted", "http error 403", "http error 412", "http error 429", "risk control"):
		return "LINK_ACCESS_RESTRICTED"
	case includes(message, "max-filesize", "larger than", "file is too large"):
		return "LINK_TOO_LARGE"
	case includes(message, "does not pass filter", "does not pass the filter"):
		return "MEDIA_TOO_LONG"
	case includes(message, "http error 404", "video is unavailable", "not found", "已删除"):
		return "LINK_VIDEO_UNAVAILABLE"
	case includes(message, "connection", "timed out", "network", "unable to download webpage", "name resolution", "certificate verify"):
		return "LINK_NETWORK_ERROR"
	default:
		return "LINK_DOWNLOAD_FAILED"
	}
}

func includes(text string, phrases ...string) bool {
	for _, phrase := range phrases {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}
