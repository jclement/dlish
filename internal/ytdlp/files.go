package ytdlp

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// mediaStem is the base name of everything yt-dlp writes.
const mediaStem = "media"

const infoName = mediaStem + ".info.json"

// Role says what a downloaded file is.
type Role string

const (
	RoleMedia     Role = "media"
	RoleThumbnail Role = "thumbnail"
	RoleSubtitle  Role = "subtitle"
	RoleInfo      Role = "info"
)

// File is one result of a download.
type File struct {
	Path string // absolute when the download folder was
	Role Role
	Lang string // of a subtitle, such as "en"
}

// Result is a finished download. Chapters are inside the media file and in the info file.
type Result struct {
	Files []File
}

// Only these extensions leave the download folder. A hostile manifest has delivered a .desktop
// file as a "subtitle" before.
var (
	videoExtensions = []string{".mkv", ".mp4", ".webm", ".mov", ".m4v", ".avi", ".flv", ".ts", ".3gp", ".ogv"}
	audioExtensions = []string{".m4a", ".opus", ".mp3", ".ogg", ".oga", ".flac", ".wav", ".aac", ".mka", ".weba", ".alac", ".ac3"}
	imageExtensions = []string{".jpg", ".jpeg", ".png", ".webp"}
	subExtensions   = []string{".srt", ".vtt", ".ass", ".ssa", ".ttml", ".lrc"}
)

func roleOf(extension string) Role {
	switch {
	case slices.Contains(videoExtensions, extension), slices.Contains(audioExtensions, extension):
		return RoleMedia
	case slices.Contains(imageExtensions, extension):
		return RoleThumbnail
	case slices.Contains(subExtensions, extension):
		return RoleSubtitle
	}
	return ""
}

// collect lists what a finished download left in dir. Unknown files are ignored; links and
// folders are too, because only yt-dlp's own regular files are expected.
func collect(dir string) (Result, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Result{}, fmt.Errorf("listing the download folder: %w", err)
	}
	var result Result
	media := -1
	for _, entry := range entries {
		file, ok := identify(entry)
		if !ok {
			continue
		}
		file.Path = filepath.Join(dir, entry.Name())
		if file.Role != RoleMedia {
			result.Files = append(result.Files, file)
			continue
		}
		// An interrupted conversion can leave its source beside the finished file. The conversion
		// target is always mkv, so that one wins.
		switch {
		case media < 0:
			media = len(result.Files)
			result.Files = append(result.Files, file)
		case filepath.Ext(file.Path) == ".mkv":
			result.Files[media] = file
		}
	}
	if media < 0 {
		return Result{}, errors.New("yt-dlp finished but left no media file")
	}
	return result, nil
}

// identify recognises media.<ext>, media.<lang>.<ext> for subtitles, and media.info.json.
func identify(entry fs.DirEntry) (File, bool) {
	name := entry.Name()
	if !entry.Type().IsRegular() {
		return File{}, false
	}
	if name == infoName {
		return File{Role: RoleInfo}, true
	}
	rest, ours := strings.CutPrefix(name, mediaStem+".")
	if !ours {
		return File{}, false
	}
	lang, extension := "", "."+rest
	if dot := strings.LastIndexByte(rest, '.'); dot >= 0 {
		lang, extension = rest[:dot], rest[dot:]
	}
	role := roleOf(extension)
	// Only subtitles have a middle part; media.f137.mp4 is an unmerged half of a video.
	if role == "" || (lang != "" && role != RoleSubtitle) {
		return File{}, false
	}
	return File{Role: role, Lang: lang}, true
}
