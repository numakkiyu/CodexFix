package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"

	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Media is deliberately a separate user process. The service has no file-open API.
type movie struct {
	path, id string
	info     os.FileInfo
	metadata map[string]any
	duration float64
}

func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
func raw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
func command(ctx context.Context, bin string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, bin, args...)
	c.Env = []string{}
	for _, k := range []string{"PATH", "SystemRoot", "WINDIR", "TMP", "TEMP", "TMPDIR", "LANG"} {
		if v := os.Getenv(k); v != "" {
			c.Env = append(c.Env, k+"="+v)
		}
	}
	pipe, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = c.Start(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(pipe, 4<<20))
	if err != nil || len(data) >= 4<<20 {
		c.Process.Kill()
		c.Wait()
		return nil, errors.New("decoder output limit")
	}
	if err = c.Wait(); err != nil {
		return nil, fmt.Errorf("%s failed: %w", bin, err)
	}
	return data, nil
}
func (f *movie) demuxer() string {
	switch strings.ToLower(filepath.Ext(f.path)) {
	case ".mp4", ".m4v", ".mov":
		return "mov"
	case ".mkv", ".webm":
		return "matroska"
	case ".avi":
		return "avi"
	}
	return ""
}
func (f *movie) probe(ctx context.Context) error {
	if f.demuxer() == "" {
		return errors.New("expected MP4, MOV, MKV, WebM or AVI")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := command(ctx, "ffprobe", "-v", "error", "-f", f.demuxer(), "-show_entries", "format=duration:stream=codec_type,width,height,avg_frame_rate,duration", "-of", "json", f.path)
	if err != nil {
		return err
	}
	x := gjson.ParseBytes(data)
	v := x.Get(`streams.#(codec_type=="video")`)
	f.duration = v.Get("duration").Float()
	if f.duration <= 0 {
		f.duration = x.Get("format.duration").Float()
	}
	frac := strings.Split(v.Get("avg_frame_rate").String(), "/")
	if !v.Exists() || !(f.duration > 0 && f.duration < 86400) || len(frac) != 2 {
		return errors.New("invalid media")
	}
	a, _ := strconv.ParseFloat(frac[0], 64)
	d, _ := strconv.ParseFloat(frac[1], 64)
	if !(a/d > 0 && a/d <= 1000) || v.Get("width").Int()*v.Get("height").Int() > 36000000 {
		return errors.New("unsupported video parameters")
	}
	f.metadata = map[string]any{"duration_seconds": f.duration, "width": v.Get("width").Int(), "height": v.Get("height").Int(), "source_fps": a / d, "has_audio": x.Get(`streams.#(codec_type=="audio")`).Exists()}
	return nil
}
func (f *movie) decode(ctx context.Context, t float64, mime string, args ...string) (string, error) {
	info, err := os.Stat(f.path)
	if err != nil || !os.SameFile(f.info, info) || !info.ModTime().Equal(f.info.ModTime()) || info.Size() != f.info.Size() {
		return "", errors.New("video file changed")
	}
	pre := []string{"-nostdin", "-v", "error", "-threads", "2", "-f", f.demuxer(), "-ss", number(t), "-i", f.path}
	data, err := command(ctx, "ffmpeg", append(append(pre, args...), "pipe:1")...)
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", fmt.Errorf("empty %s at %.3fs", mime, t)
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}
func (f *movie) read(ctx context.Context, v gjson.Result) (map[string]any, error) {
	from := v.Get("start_seconds").Float()
	end := math.Min(f.duration, v.Get("end_seconds").Float())
	bad := errors.New("unsupported clip, crop or decode budget")
	if !(from >= 0 && end > from && end-from <= 60) {
		return nil, bad
	}
	result := map[string]any{}
	for _, mod := range v.Get("modalities").Array() {
		switch mod.String() {
		case "audio":
			u, err := f.decode(ctx, from, "audio/wav", "-t", number(end-from), "-vn", "-ar", "16000", "-ac", "1", "-f", "wav")
			if err != nil {
				return nil, err
			}
			result["audio"] = map[string]any{"start_seconds": from, "audio_url": u}
		case "frames":
			opts := v.Get("frames")
			fps := opts.Get("fps").Float()
			if !(fps > 0 && fps <= 12 && math.Ceil((end-from)*fps) <= 48) || opts.Get("crop").IsObject() {
				return nil, bad
			}
			scale := "scale=1280:720:force_original_aspect_ratio=decrease"
			if sz := opts.Get("size"); sz.IsObject() {
				w, h := sz.Get("width").Int(), sz.Get("height").Int()
				if w <= 0 || h <= 0 || w > 1920 || h > 1920 || w*h > 2200000 {
					return nil, bad
				}
				scale = fmt.Sprintf("scale=%d:%d", w, h)
			}
			var frames []any
			size := 0
			for i := 0; i < int(math.Ceil((end-from)*fps)); i++ {
				t := from + float64(i)/fps
				if t >= end {
					break
				}
				u, err := f.decode(ctx, t, "image/jpeg", "-frames:v", "1", "-vf", scale, "-f", "image2pipe", "-vcodec", "mjpeg", "-q:v", "3")
				if err != nil {
					return nil, err
				}
				size += len(u)
				if size > 20<<20 {
					return nil, bad
				}
				frames = append(frames, map[string]any{"timestamp_seconds": t, "image_url": u})
			}
			result["frames"] = frames
		default:
			return nil, bad
		}
	}
	if len(result) == 0 {
		return nil, bad
	}
	return result, nil
}
func video(ctx context.Context, args []string) error {
	if elevated() {
		return errors.New("run video as an ordinary user")
	}
	if len(args) != 1 {
		return errors.New("video FILE")
	}
	path, err := filepath.Abs(args[0])
	if err != nil || strings.HasPrefix(path, `\\`) {
		return errors.New("expected local file")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("expected regular file")
	}
	f := movie{path: path, info: info, id: randomID()[:32]}
	if err = f.probe(ctx); err != nil {
		return err
	}
	return f.attach(ctx)
}
