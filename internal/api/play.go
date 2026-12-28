// Serving videos to the player: the file itself, its streams repackaged, or converted. See the package
// playback for how.
package api

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/captions"
	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/playback"
	"github.com/jclement/dlish/internal/store"
)

const (
	// stallLimit is how long a browser may take nothing. One that is paused does just that, and asks
	// again from where it was if it was cut off.
	stallLimit = 10 * time.Minute
	// pieceLimit is for making and sending one piece of a video.
	pieceLimit = 5 * time.Minute

	wayFile, wayRemux, wayConvert = "file", "remux", "convert"
	unknownLanguage               = "und"

	// playFolder is where converted pieces are, inside the folder for settings.
	playFolder = "cache/play"
)

var languageTag = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8})*$`)

// viewerName is what a page calls itself, so that two of them are told apart.
var viewerName = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// player holds what playing needs between requests.
type player struct {
	probes    *playback.Prober
	remuxer   *playback.Remuxer
	converter *playback.Converter
}

func newPlayer(tools playback.Tools, cache string) (*player, error) {
	converter, err := playback.NewConverter(tools, cache)
	if err != nil {
		return nil, err
	}
	return &player{probes: &playback.Prober{Tools: tools}, remuxer: playback.NewRemuxer(tools, cache), converter: converter}, nil
}

// ---- Opening ----

// openVideo opens a video's file and finds out what it holds. The caller closes the file.
func (s *Server) openVideo(ctx context.Context, id int64) (playback.Source, error) {
	library, file, err := s.Store.MediaFile(ctx, id)
	if err != nil {
		return playback.Source{}, err
	}
	opened, err := openFiled(library, file.Path)
	if err != nil {
		return playback.Source{}, err
	}
	source, err := s.player.probes.Open(ctx, strconv.FormatInt(library.ID, 10)+"/"+file.Path, opened)
	if err != nil {
		_ = opened.Close()
		return playback.Source{}, playFailure(err)
	}
	return source, nil
}

// openFiled is filing.OpenFiled with a sentence for the person who wanted to watch.
func openFiled(library model.Library, name string) (*os.File, error) {
	file, err := filing.OpenFiled(library, name)
	switch {
	case errors.Is(err, filing.ErrNotMounted):
		return nil, conflict("The disk of the library " + library.Name + " is not there now. Check that it is mounted, then try again.")
	case errors.Is(err, fs.ErrNotExist):
		return nil, notFound("The file is no longer where dlish put it. It may have been moved or deleted by hand.")
	case err != nil:
		slog.Warn("opening a video", "error", err)
		return nil, conflict("dlish cannot read this file now. Check the disk of the library " + library.Name + ", then try again.")
	}
	return file, nil
}

// ---- What there is to play ----

func (s *Server) getPlayback(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	video, err := s.Store.GetPlayable(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("This video is not on disk, so it cannot be played.")
	}
	if err != nil {
		return nil, err
	}
	source, err := s.openVideo(r.Context(), id)
	if err != nil {
		return nil, err
	}
	_ = source.File.Close()

	info, base := source.Info, prefix+"/items/"+strconv.FormatInt(id, 10)
	shown := Playback{Video: showCard(video.Card), ShowTitle: video.ShowName, Description: video.Item.Media.Description,
		IsAudio: info.Video == nil, Ways: waysToPlay(info, base), Captions: []Captions{}, Chapters: []Chapter{}}
	if info.Duration > 0 { // the file knows better than the site
		shown.Video.DurationSeconds = int64(info.Duration.Seconds())
	}
	if info.Video != nil {
		shown.Width, shown.Height = info.Video.Width, info.Video.Height
	}
	for _, chapter := range info.Chapters {
		shown.Chapters = append(shown.Chapters, Chapter{StartSeconds: chapter.Start.Seconds(), Title: chapter.Title})
	}
	for _, file := range video.Files {
		if language, ok := captionLanguage(file); ok {
			shown.Captions = append(shown.Captions, Captions{Language: language, URL: base + "/captions/" + url.PathEscape(path.Base(file.Path))})
		}
	}
	if video.Next != nil {
		next := showCard(*video.Next)
		shown.Next = &next
	}
	return shown, nil
}

func waysToPlay(info playback.Info, base string) []Way {
	ways := []Way{}
	if kind := info.FileType(); kind != "" {
		ways = append(ways, Way{Kind: wayFile, Type: kind, URL: base + "/file"})
	}
	if kind := info.RemuxType(); kind != "" {
		ways = append(ways, Way{Kind: wayRemux, Type: kind, URL: base + "/remux/" + playback.PlaylistName})
	}
	return append(ways, Way{Kind: wayConvert, Type: info.ConvertType(), URL: base + "/convert/{viewer}/" + playback.PlaylistName + "?at={at}"})
}

// captionLanguage reads the language from a subtitle file's name, such as "Title [id].en.srt".
func captionLanguage(file store.File) (string, bool) {
	name := strings.ToLower(path.Ext(file.Path))
	if file.Kind != string(filing.FileSubtitle) || name != ".srt" && name != ".vtt" {
		return "", false
	}
	base := path.Base(file.Path)
	stem := base[:len(base)-len(name)]
	// The ID in brackets ends every name dlish gives, and what follows it is the language.
	if at := strings.LastIndex(stem, "]."); at >= 0 && languageTag.MatchString(stem[at+2:]) {
		return stem[at+2:], true
	}
	return unknownLanguage, true
}

// ---- The file itself ----

func (s *Server) getFile(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeError(w, err)
		return
	}
	done, ok := s.Queue.Playing(id)
	if !ok {
		writeError(w, conflict("This video is moving. Try again in a moment."))
		return
	}
	defer time.AfterFunc(30*time.Second, done) // keep the claim between range or piece requests
	source, err := s.openVideo(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	defer func() { _ = source.File.Close() }()
	status, err := source.File.Stat()
	if err != nil {
		writeError(w, err)
		return
	}
	kind, _, _ := strings.Cut(source.Info.FileType(), ";")
	if kind == "" {
		kind = "application/octet-stream"
	}
	mediaHeaders(w, kind)
	// With this a browser continues a broken transfer only if the file is still the same.
	w.Header().Set("ETag", `"`+strconv.FormatInt(status.Size(), 36)+"-"+strconv.FormatInt(status.ModTime().UnixNano(), 36)+`"`)
	setDeadlines(w, stallLimit)
	http.ServeContent(&patientWriter{ResponseWriter: w}, r, "", status.ModTime(), source.File)
}

// mediaHeaders marks an answer as media and nothing else: opened as a page it could run nothing.
func mediaHeaders(w http.ResponseWriter, kind string) {
	header := w.Header()
	header.Set("Content-Type", kind)
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	header.Set("Cache-Control", "private, no-cache")
}

// patientWriter lets an answer take as long as it needs while the browser goes on reading.
type patientWriter struct {
	http.ResponseWriter
	extended time.Time
}

func (p *patientWriter) Write(content []byte) (int, error) {
	if now := time.Now(); now.Sub(p.extended) > time.Second {
		p.extended = now
		setDeadlines(p.ResponseWriter, stallLimit)
	}
	return p.ResponseWriter.Write(content)
}

// ---- Pieces ----

// getRemux serves the file's own streams, repackaged.
func (s *Server) getRemux(w http.ResponseWriter, r *http.Request) {
	s.servePieces(w, r, func(w http.ResponseWriter, source playback.Source) error {
		name := r.PathValue("piece")
		if source.Info.RemuxType() == "" {
			return playback.ErrNoPiece
		}
		if name == playback.PlaylistName {
			return writePlaylist(w, source.Info.RemuxPlaylist())
		}
		n, isPiece := playback.PieceNumber(name)
		if !isPiece && name != playback.HeaderName {
			return playback.ErrNoPiece
		}
		mediaHeaders(w, "video/mp4")
		if isPiece {
			return s.player.remuxer.Piece(r.Context(), source, n, w)
		}
		return s.player.remuxer.Header(r.Context(), source, w)
	})
}

// getConverted serves the video converted to what every browser plays.
func (s *Server) getConverted(w http.ResponseWriter, r *http.Request) {
	viewer := r.PathValue("viewer")
	if !viewerName.MatchString(viewer) {
		writeError(w, notFound("dlish has no such address."))
		return
	}
	s.servePieces(w, r, func(w http.ResponseWriter, source playback.Source) error {
		if r.PathValue("piece") == playback.PlaylistName {
			at, _ := strconv.Atoi(r.URL.Query().Get("at")) // without it, from the start
			return writePlaylist(w, source.Info.ConvertPlaylist(time.Duration(min(max(at, 0), int(longestVideo.Seconds())))*time.Second))
		}
		made, err := s.convertedPiece(r, source, viewer)
		if err != nil {
			return err
		}
		defer func() { _ = made.Close() }()
		mediaHeaders(w, "video/mp4")
		_, err = io.Copy(w, made)
		return err
	})
}

func (s *Server) convertedPiece(r *http.Request, source playback.Source, viewerID string) (*os.File, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	item, err := s.Store.GetItem(r.Context(), id)
	if err != nil {
		return nil, err
	}
	viewer, name := playback.Viewer{ID: viewerID, Item: id, Title: item.Media.Title}, r.PathValue("piece")
	if n, ok := playback.PieceNumber(name); ok {
		return s.player.converter.Piece(r.Context(), source, viewer, n)
	}
	if name != playback.HeaderName {
		return nil, playback.ErrNoPiece
	}
	from, _ := strconv.Atoi(r.URL.Query().Get(playback.FromKey))
	return s.player.converter.Header(r.Context(), source, viewer, max(from, 0))
}

// deleteConversion is a page saying that it is done, so that the next viewer need not wait.
func (s *Server) deleteConversion(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err == nil {
		s.player.converter.Leave(r.PathValue("viewer"), id)
	}
	return nil, err
}

// servePieces runs serve on an open video and turns its error into an answer.
func (s *Server) servePieces(w http.ResponseWriter, r *http.Request, serve func(w http.ResponseWriter, source playback.Source) error) {
	setDeadlines(w, pieceLimit)
	id, err := pathID(r)
	if err != nil {
		writeError(w, err)
		return
	}
	done, ok := s.Queue.Playing(id)
	if !ok {
		writeError(w, conflict("This video is moving. Try again in a moment."))
		return
	}
	defer time.AfterFunc(30*time.Second, done) // keep the claim between range or piece requests
	source, err := s.openVideo(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	defer func() { _ = source.File.Close() }()
	begun := &begunWriter{ResponseWriter: w}
	err = serve(begun, source)
	switch {
	case err == nil:
	case begun.begun || r.Context().Err() != nil:
		// Half a piece must not look like a whole one, so break the connection. The player asks again.
		panic(http.ErrAbortHandler)
	default:
		writeError(w, playFailure(err))
	}
}

// begunWriter knows whether it is too late for an error message.
type begunWriter struct {
	http.ResponseWriter
	begun bool
}

func (b *begunWriter) Write(content []byte) (int, error) {
	b.begun = true
	return b.ResponseWriter.Write(content)
}

// playFailure puts what went wrong while playing into a sentence.
func playFailure(err error) error {
	var busy *playback.BusyError
	switch {
	case errors.As(err, &busy):
		return conflict("Another screen is watching “" + busy.Title + "”, which dlish has to convert, and it converts one video " +
			"at a time. Wait until that is finished, or close it there.")
	case errors.Is(err, playback.ErrCacheFull):
		return conflict("The disk with dlish's settings is almost full, so there is no room to convert this video for your browser. Free some space, then try again.")
	case errors.Is(err, playback.ErrEnded):
		return conflict("The conversion was stopped. Press play to start it again.")
	case errors.Is(err, playback.ErrNoPiece):
		return notFound("This video has no such part.")
	case errors.Is(err, playback.ErrUnplayable):
		slog.Warn("playing a video", "error", err)
		return conflict("dlish cannot read this file. It may be damaged. Delete it and download it again.")
	}
	return err
}

func writePlaylist(w http.ResponseWriter, playlist string) error {
	mediaHeaders(w, "application/vnd.apple.mpegurl")
	_, err := io.WriteString(w, playlist)
	return err
}

// ---- Captions ----

// getCaptions serves a subtitle file as WebVTT, in which its text can only be text.
func (s *Server) getCaptions(w http.ResponseWriter, r *http.Request) {
	cues, err := s.readCaptions(r)
	if err != nil {
		writeError(w, err)
		return
	}
	mediaHeaders(w, "text/vtt; charset=utf-8")
	_ = captions.WriteVTT(w, cues) // the caller has gone, and there is nobody to tell
}

func (s *Server) readCaptions(r *http.Request) ([]captions.Cue, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	files, err := s.Store.ListFiles(r.Context(), id)
	if err != nil {
		return nil, err
	}
	// The name only picks one of the video's own files. It is never used as a path.
	at := slices.IndexFunc(files, func(file store.File) bool {
		_, isCaptions := captionLanguage(file)
		return isCaptions && path.Base(file.Path) == r.PathValue("name")
	})
	if at < 0 {
		return nil, notFound("This video has no such subtitles.")
	}
	library, err := s.Store.GetLibrary(r.Context(), files[at].LibraryID)
	if err != nil {
		return nil, err
	}
	file, err := openFiled(library, files[at].Path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	cues, err := captions.Read(file)
	if errors.Is(err, captions.ErrTooLarge) {
		return nil, conflict("This subtitle file is far too large to be one, so dlish does not show it.")
	}
	return cues, err
}
