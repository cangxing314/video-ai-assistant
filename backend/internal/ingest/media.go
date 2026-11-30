package ingest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"videoassistant/backend/internal/tasks"
)

var cueTimes = regexp.MustCompile(`^([0-9:]+[.,][0-9]{3})[ \t]+-->[ \t]+([0-9:]+[.,][0-9]{3})(?:[ \t].*)?$`)

func probeSubtitle(path, mime string) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	separator := ","
	if mime == mimeVTT {
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return 0, err
			}
			return 0, ErrInvalidMedia
		}
		header := strings.TrimPrefix(scanner.Text(), "\uFEFF")
		if header != "WEBVTT" && !strings.HasPrefix(header, "WEBVTT ") && !strings.HasPrefix(header, "WEBVTT\t") {
			return 0, ErrInvalidMedia
		}
		separator = "."
	}
	var duration int64
	for scanner.Scan() {
		cue, matched, err := readCueTiming(scanner.Text(), separator)
		if err != nil {
			return 0, err
		}
		if matched {
			duration = max(duration, cue.EndMS)
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return 0, ErrInvalidMedia
		}
		return 0, err
	}
	if duration == 0 {
		return 0, ErrInvalidMedia
	}
	return duration, nil
}

func readCueTiming(line, separator string) (SubtitleCue, bool, error) {
	times := cueTimes.FindStringSubmatch(strings.TrimSpace(line))
	if times == nil {
		return SubtitleCue{}, false, nil
	}
	start, startOK := parseTimestamp(times[1], separator)
	end, endOK := parseTimestamp(times[2], separator)
	if !startOK || !endOK || start >= end {
		return SubtitleCue{}, true, ErrInvalidMedia
	}
	return SubtitleCue{StartMS: start, EndMS: end}, true, nil
}

func parseTimestamp(value, separator string) (int64, bool) {
	head, fraction, ok := strings.Cut(value, separator)
	if !ok {
		return 0, false
	}
	fields := strings.Split(head, ":")
	if len(fields) == 2 && separator == "." {
		fields = append([]string{"00"}, fields...)
	}
	if len(fields) != 3 || len(fields[0]) < 2 || len(fields[1]) != 2 || len(fields[2]) != 2 {
		return 0, false
	}
	hours, hourErr := strconv.ParseUint(fields[0], 10, 32)
	minutes, minErr := strconv.ParseUint(fields[1], 10, 8)
	seconds, secErr := strconv.ParseUint(fields[2], 10, 8)
	millis, msErr := strconv.ParseUint(fraction, 10, 16)
	if hourErr != nil || minErr != nil || secErr != nil || msErr != nil || minutes >= 60 || seconds >= 60 || millis >= 1000 {
		return 0, false
	}
	return int64(((hours*60+minutes)*60+seconds)*1000 + millis), true
}

type videoMetadata struct {
	DurationMS     int64              `json:"-"`
	AudioTracks    []tasks.MediaTrack `json:"audio_tracks"`
	SubtitleTracks []tasks.MediaTrack `json:"subtitle_tracks"`
}

func probeVideo(ctx context.Context, executable, path string) (videoMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	result, err := exec.CommandContext(ctx, executable, "-v", "error", "-protocol_whitelist", "file",
		"-f", "mov", "-enable_drefs", "0", "-show_entries",
		"format=duration:stream=index,codec_name,codec_type:stream_tags=language:stream_disposition=attached_pic,default",
		"-of", "json", "-i", path).Output()
	if ctx.Err() != nil {
		return videoMetadata{}, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return videoMetadata{}, ErrInvalidMedia
	}
	if err != nil {
		return videoMetadata{}, err
	}
	return decodeVideoMetadata(result)
}

func decodeVideoMetadata(result []byte) (videoMetadata, error) {
	var metadata struct {
		Format  struct{ Duration string }
		Streams []struct {
			Index       int
			Codec       string `json:"codec_name"`
			CodecType   string `json:"codec_type"`
			Tags        struct{ Language string }
			Disposition struct {
				AttachedPic int `json:"attached_pic"`
				Default     int
			}
		}
	}
	if err := json.Unmarshal(result, &metadata); err != nil {
		return videoMetadata{}, ErrInvalidMedia
	}
	seconds, err := strconv.ParseFloat(metadata.Format.Duration, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 || seconds >= float64(math.MaxInt64)/1000 {
		return videoMetadata{}, ErrInvalidMedia
	}
	video := videoMetadata{
		DurationMS: int64(math.Ceil(seconds * 1000)), AudioTracks: []tasks.MediaTrack{}, SubtitleTracks: []tasks.MediaTrack{},
	}
	hasVideo := false
	for _, stream := range metadata.Streams {
		track := tasks.MediaTrack{
			Index: stream.Index, Codec: stream.Codec, Language: stream.Tags.Language, Default: stream.Disposition.Default == 1,
		}
		switch stream.CodecType {
		case "video":
			// MP4 封面也会被 ffprobe 标成 video，只有普通视频轨才能通过检查。
			hasVideo = hasVideo || stream.Disposition.AttachedPic == 0
		case "audio":
			video.AudioTracks = append(video.AudioTracks, track)
		case "subtitle":
			video.SubtitleTracks = append(video.SubtitleTracks, track)
		}
	}
	if !hasVideo {
		return videoMetadata{}, ErrInvalidMedia
	}
	return video, nil
}
