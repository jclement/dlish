package ytdlp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// formatFields are the parts of a format worth keeping in an archive. This is a list of what may
// stay, because extractors add new places for addresses and tokens to formats all the time.
var formatFields = []string{
	"format_id", "format", "format_note", "ext", "container", "protocol", "resolution",
	"width", "height", "fps", "aspect_ratio", "dynamic_range", "vcodec", "acodec",
	"tbr", "vbr", "abr", "asr", "audio_channels", "filesize", "filesize_approx",
	"language", "quality", "video_ext", "audio_ext",
}

// secretFields are removed wherever they occur. Those above the blank line may hold credentials;
// the rest hold signed media addresses, which also expire and so are worthless later.
var secretFields = []string{
	"http_headers", "headers", "cookies", "cookie", "authorization", "downloader_options",
	"request_data", "hls_aes", "extra_param_to_segment_url", "extra_param_to_key_url",
	"username", "password", "token", "access_token", "video_password",

	"manifest_url", "fragment_base_url", "fragments", "play_path", "player_url", "page_url",
	"tc_url", "rtmp_conn", "hls_media_playlist_data", "automatic_captions", "subtitles",
	"requested_formats", "requested_subtitles", "requested_downloads",
}

// scrubInfoFile rewrites info.json without cookies, headers and signed addresses. If it cannot,
// it removes the file: a missing sidecar is better than a leaked session.
func scrubInfoFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading info.json: %w", err)
	}
	clean, err := scrubInfo(data)
	if err == nil {
		// Written beside the original and renamed, so a crash never leaves a half-cleaned file.
		temporary := path + ".tmp"
		if err = os.WriteFile(temporary, clean, 0o644); err == nil {
			err = os.Rename(temporary, path)
		}
	}
	if err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("cleaning info.json: %w", err)
	}
	return nil
}

func scrubInfo(data []byte) ([]byte, error) {
	root, err := parseInfo(data)
	if err != nil {
		return nil, err
	}
	// For a single-format video the root doubles as the format, so this is a media address.
	delete(root, "url")
	if formats := root.objects("formats"); formats != nil {
		for _, format := range formats {
			keepOnly(format, formatFields)
		}
		root["formats"] = formats
	}
	removeSecrets(map[string]any(root))

	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(root); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func keepOnly(object info, fields []string) {
	for key := range object {
		if !slices.Contains(fields, key) {
			delete(object, key)
		}
	}
}

func removeSecrets(value any) {
	switch value := value.(type) {
	case map[string]any:
		for key, inner := range value {
			// yt-dlp uses a leading "__" for internal values it did not mean to publish.
			if strings.HasPrefix(key, "__") || slices.Contains(secretFields, strings.ToLower(key)) {
				delete(value, key)
				continue
			}
			removeSecrets(inner)
		}
	case []any:
		for _, inner := range value {
			removeSecrets(inner)
		}
	}
}
