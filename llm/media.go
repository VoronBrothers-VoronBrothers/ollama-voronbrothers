package llm

import (
	"bytes"
	"net/http"
	"strings"
)

func NewMediaData(id int, data []byte) MediaData {
	return MediaData{
		Data: data,
		ID:   id,
		Kind: DetectMediaKind(data),
	}
}

func DetectMediaKind(data []byte) MediaKind {
	if _, ok := AudioFormat(data); ok {
		return MediaKindAudio
	}
	if IsVideoFormat(data) {
		return MediaKindVideo
	}
	if strings.HasPrefix(http.DetectContentType(data), "image/") {
		return MediaKindImage
	}
	return MediaKindUnknown
}

// IsVideoFormat reports whether data looks like a video container by magic
// bytes: MP4/MOV (ftyp box at offset 4), WebM/MKV (EBML magic), AVI (RIFF
// with "AVI "). llama.cpp mtmd decodes video by content via ffmpeg/ffprobe,
// so the server needs no MIME sniffing beyond this.
func IsVideoFormat(data []byte) bool {
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		return true
	}
	if len(data) >= 4 && data[0] == 0x1a && data[1] == 0x45 && data[2] == 0xdf && data[3] == 0xa3 {
		return true // EBML (WebM / Matroska)
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "AVI " {
		return true
	}
	return false
}

func AudioFormat(data []byte) (string, bool) {
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE")) {
		return "wav", true
	}
	if len(data) >= 3 && bytes.Equal(data[:3], []byte("ID3")) {
		return "mp3", true
	}
	if len(data) >= 2 && data[0] == 0xff && data[1]&0xe0 == 0xe0 {
		return "mp3", true
	}
	return "", false
}
