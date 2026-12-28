// The settings page, and cookies.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/jclement/dlish/internal/egress"
	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
)

const (
	settingAllowedLAN = "allowed_lan" // a JSON list
	mostDownloads     = 10
	cookieFolder      = "cookies" // in the config folder
)

// AllowedNetworks returns the private networks that downloads may reach.
func AllowedNetworks(ctx context.Context, from *store.Store) ([]string, error) {
	text, err := from.GetSetting(ctx, settingAllowedLAN, "[]")
	if err != nil {
		return nil, err
	}
	networks := []string{}
	if err := json.Unmarshal([]byte(text), &networks); err != nil {
		return nil, fmt.Errorf("reading the allowed networks: %w", err)
	}
	return networks, nil
}

func (s *Server) getSettings(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.settings(r.Context())
}

func (s *Server) settings(ctx context.Context) (Settings, error) {
	settings := Settings{YtdlpChannel: string(s.Versions.Status().Channel)}
	update, err := s.Store.GetSetting(ctx, queue.SettingAutoUpdate, "true")
	if err != nil {
		return settings, err
	}
	settings.AutoUpdate = update == "true"
	downloads, err := s.Store.GetSetting(ctx, queue.SettingMaxDownloads, strconv.Itoa(queue.DefaultMaxDownloads))
	if err != nil {
		return settings, err
	}
	if settings.MaxDownloads, err = strconv.Atoi(downloads); err != nil {
		settings.MaxDownloads = queue.DefaultMaxDownloads // as the queue does
	}
	settings.AllowedLAN, err = AllowedNetworks(ctx, s.Store)
	return settings, err
}

func (s *Server) putSettings(_ http.ResponseWriter, r *http.Request) (any, error) {
	given, err := decode[Settings](r)
	if err != nil {
		return nil, err
	}
	channel := updater.Channel(given.YtdlpChannel)
	if channel != updater.Nightly && channel != updater.Stable {
		return nil, invalid("Choose nightly or stable for yt-dlp.")
	}
	if given.MaxDownloads < 1 || given.MaxDownloads > mostDownloads {
		return nil, invalid(fmt.Sprintf("Choose from 1 to %d downloads at a time.", mostDownloads))
	}
	allow, err := egress.ParseAllow(given.AllowedLAN)
	if err != nil {
		return nil, invalid(sentences(err))
	}
	networks, err := json.Marshal(orEmpty(given.AllowedLAN))
	if err != nil {
		return nil, err
	}
	ctx := context.WithoutCancel(r.Context())
	if channel != s.Versions.Status().Channel {
		if err := s.Versions.SetChannel(channel); err != nil {
			return nil, err
		}
	}
	for name, value := range map[string]string{
		queue.SettingAutoUpdate:   strconv.FormatBool(given.AutoUpdate),
		queue.SettingMaxDownloads: strconv.Itoa(given.MaxDownloads),
		settingAllowedLAN:         string(networks),
	} {
		if err := s.Store.SetSetting(ctx, name, value); err != nil {
			return nil, err
		}
	}
	s.Proxy.SetAllow(allow)
	s.Queue.Changes.Status()
	s.Queue.Wake()
	return s.settings(ctx)
}

// ---- Cookies ----

func (s *Server) getCookies(_ http.ResponseWriter, r *http.Request) (any, error) {
	stored, err := s.Store.ListCookies(r.Context())
	if err != nil {
		return nil, err
	}
	shown := []Cookies{}
	for _, cookie := range stored {
		shown = append(shown, showCookies(cookie))
	}
	return shown, nil
}

func showCookies(cookie store.Cookie) Cookies {
	shown := Cookies{Site: cookie.Site}
	if !cookie.LastOKAt.IsZero() {
		shown.LastOKAt = &cookie.LastOKAt
	}
	return shown
}

var hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// cookieSite reads the site from the path. It also names the file, so only host names pass.
func cookieSite(r *http.Request) (string, error) {
	site := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(r.PathValue("site"))), "www.")
	if len(site) > 200 || !hostName.MatchString(site) {
		return "", invalid("Name the site by its address, such as example.com.")
	}
	return site, nil
}

func (s *Server) putCookies(_ http.ResponseWriter, r *http.Request) (any, error) {
	site, err := cookieSite(r)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	content := strings.ReplaceAll(string(body), "\r\n", "\n")
	if err := checkCookies(site, content); err != nil {
		return nil, err
	}
	ctx := context.WithoutCancel(r.Context())
	folder := filepath.Join(s.ConfigDir, cookieFolder)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, fmt.Errorf("creating the cookies folder: %w", err)
	}
	path := filepath.Join(folder, site+".txt")
	if err := writeFile(path, []byte(content), 0o600); err != nil {
		return nil, err
	}
	if err := s.Store.SaveCookie(ctx, site, path); err != nil {
		return nil, err
	}
	if err := s.Queue.RetrySignIn(ctx, site, true); err != nil {
		return nil, err
	}
	return Cookies{Site: site}, nil
}

// checkCookies accepts the Netscape format, which is what yt-dlp reads, with a cookie for the site.
func checkCookies(site, content string) error {
	found := false
	for line := range strings.Lines(content) {
		line = strings.TrimPrefix(strings.TrimRight(line, "\n"), "#HttpOnly_")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 7 {
			return invalid("That is not a cookies.txt file. Export it in the Netscape format.")
		}
		domain := strings.TrimPrefix(strings.ToLower(fields[0]), ".")
		found = found || domain == site || strings.HasSuffix(domain, "."+site) || strings.HasSuffix(site, "."+domain)
	}
	if !found {
		return invalid("That file has no cookies for " + site + ". Export it while you are signed in there.")
	}
	return nil
}

func (s *Server) deleteCookies(_ http.ResponseWriter, r *http.Request) (any, error) {
	site, err := cookieSite(r)
	if err != nil {
		return nil, err
	}
	// The file first: a secret must not outlive its entry. The path is made here, not read back.
	path := filepath.Join(s.ConfigDir, cookieFolder, site+".txt")
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("deleting cookies: %w", err)
	}
	return nil, s.Store.DeleteCookie(context.WithoutCancel(r.Context()), site)
}

// ---- Files ----

// writeFile replaces a file in one step, so that a crash leaves the old one or the new one.
func writeFile(path string, content []byte, mode os.FileMode) (err error) {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(temporary.Name())
			err = fmt.Errorf("writing %s: %w", path, err)
		}
	}()
	_, err = temporary.Write(content)
	if err == nil {
		err = temporary.Chmod(mode)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temporary.Name(), path)
	}
	return err
}
