package api

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
)

func (w *world) export() string {
	w.t.Helper()
	content, err := os.ReadFile(filepath.Join(w.config, exportFile))
	w.must(err)
	return string(content)
}

func TestLibraries(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	var libraries []Library
	b.want(http.StatusOK, "GET", "/libraries", nil, &libraries)
	profile := libraries[0].ProfileID
	good := Library{Name: `Odd "name": #1`, Path: filepath.Join(w.media, "odd"), Layout: model.LayoutPlain, ProfileID: profile}

	for name, change := range map[string]func(*Library){
		"no name": func(l *Library) { l.Name = " " }, "relative": func(l *Library) { l.Path = "media/x" }, "root": func(l *Library) { l.Path = "/" },
		"layout": func(l *Library) { l.Layout = "x" }, "template": func(l *Library) { l.Template = "{nonsense}/{title}" }, "profile": func(l *Library) { l.ProfileID = 99 },
	} {
		bad := good
		change(&bad)
		if failed := b.want(http.StatusBadRequest, "POST", "/libraries", bad, nil); failed.Code != codeValidation || failed.Message == "" {
			t.Errorf("%s: %+v", name, failed)
		}
	}
	var made Library
	b.want(http.StatusOK, "POST", "/libraries", good, &made)
	if filing.CheckLibrary(good.Path) != nil || !strings.Contains(w.export(), `name: "Odd \"name\": #1"`) {
		t.Errorf("the folder or the export is not right:\n%s", w.export())
	}
	b.want(http.StatusConflict, "POST", "/libraries", good, nil)
	address := "/libraries/" + strconv.FormatInt(made.ID, 10)
	made.Path = filepath.Join(w.media, "moved")
	b.want(http.StatusOK, "PUT", address, made, &made)
	if filing.CheckLibrary(made.Path) != nil {
		t.Error("the new folder is not a library")
	}
	b.want(http.StatusOK, "POST", address+"/default", nil, &libraries)
	if at := slices.IndexFunc(libraries, func(l Library) bool { return l.IsDefault }); libraries[at].ID != made.ID {
		t.Errorf("libraries: %+v", libraries)
	}
	b.want(http.StatusConflict, "DELETE", address, nil, nil)
	b.want(http.StatusNotFound, "PUT", "/libraries/99", good, nil)

	var status Status
	b.want(http.StatusOK, "GET", "/status", nil, &status)
	for _, health := range status.Libraries {
		if health.Problem != "" || health.TotalBytes == 0 {
			t.Errorf("health: %+v", health)
		}
	}
}

func TestRulesAndProfiles(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	var libraries []Library
	b.want(http.StatusOK, "GET", "/libraries", nil, &libraries)
	b.want(http.StatusBadRequest, "POST", "/rules", Rule{LibraryID: libraries[0].ID}, nil)
	b.want(http.StatusBadRequest, "POST", "/rules", Rule{LibraryID: 99, Match: Match{Sites: []string{"example.com"}}}, nil)
	var first, second Rule
	match := Match{Sites: []string{"example.com"}, LongerThanSeconds: 60}
	b.want(http.StatusOK, "POST", "/rules", Rule{LibraryID: libraries[0].ID, Match: match}, &first)
	b.want(http.StatusOK, "POST", "/rules", Rule{LibraryID: libraries[0].ID, Match: match}, &second)
	if first.UnreachableBecause != "" || second.UnreachableBecause == "" || first.Match.LongerThanSeconds != 60 {
		t.Errorf("rules: %+v, %+v", first, second)
	}
	var rules []Rule
	b.want(http.StatusOK, "GET", "/rules", nil, &rules)
	order := RuleOrder{}
	for _, rule := range slices.Backward(rules) {
		order.IDs = append(order.IDs, rule.ID)
	}
	b.want(http.StatusOK, "PUT", "/rules/order", order, &rules)
	if rules[0].ID != second.ID {
		t.Errorf("order: %+v", rules)
	}
	b.want(http.StatusConflict, "PUT", "/rules/order", RuleOrder{IDs: order.IDs[1:]}, nil)
	b.want(http.StatusOK, "DELETE", "/rules/"+strconv.FormatInt(first.ID, 10), nil, nil)

	var profile Profile
	b.want(http.StatusBadRequest, "POST", "/profiles", Profile{Name: "Bad", ExtraArgs: []string{"--exec=rm"}}, nil)
	b.want(http.StatusOK, "POST", "/profiles", Profile{Name: "Small", MaxHeight: 480}, &profile)
	if profile.SubLangs == nil || profile.ExtraArgs == nil {
		t.Error("lists are null")
	}
	address := "/profiles/" + strconv.FormatInt(profile.ID, 10)
	profile.MaxHeight = 360
	b.want(http.StatusOK, "PUT", address, profile, &profile)
	if !strings.Contains(w.export(), "max_height: 360") || !strings.Contains(w.export(), `sites: ["example.com"]`) {
		t.Errorf("export:\n%s", w.export())
	}
	b.want(http.StatusOK, "DELETE", address, nil, nil)
	b.want(http.StatusConflict, "DELETE", "/profiles/"+strconv.FormatInt(libraries[0].ProfileID, 10), nil, nil)
}

func TestSettings(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	var settings Settings
	b.want(http.StatusOK, "GET", "/settings", nil, &settings)
	if settings.MaxDownloads != 3 || settings.AllowedLAN == nil || settings.YtdlpChannel != "nightly" {
		t.Errorf("at first: %+v", settings)
	}
	good := Settings{YtdlpChannel: "stable", MaxDownloads: 2, AllowedLAN: []string{"192.0.2.0/24"}}
	for name, change := range map[string]func(*Settings){
		"channel": func(s *Settings) { s.YtdlpChannel = "x" }, "downloads": func(s *Settings) { s.MaxDownloads = 0 },
		"network": func(s *Settings) { s.AllowedLAN = []string{"home"} },
	} {
		bad := good
		change(&bad)
		if failed := b.want(http.StatusBadRequest, "PUT", "/settings", bad, nil); failed.Message == "" {
			t.Errorf("%s: no message", name)
		}
	}
	b.want(http.StatusOK, "PUT", "/settings", good, nil)
	b.want(http.StatusOK, "GET", "/settings", nil, &settings)
	if settings.YtdlpChannel != "stable" || settings.MaxDownloads != 2 || !slices.Equal(settings.AllowedLAN, good.AllowedLAN) {
		t.Errorf("after saving: %+v", settings)
	}
}

func TestCookies(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	const jar = "# Netscape HTTP Cookie File\r\n#HttpOnly_.example.com\tTRUE\t/\tTRUE\t0\tsid\ttop-secret\r\n"
	for path, text := range map[string]string{
		"/cookies/example.com": "not cookies", "/cookies/other.test": jar, "/cookies/..%2F..%2Fx": jar, "/cookies/example": jar,
	} {
		if failed := b.want(http.StatusBadRequest, "PUT", path, text, nil); strings.Contains(failed.Message, "secret") {
			t.Errorf("%s: %+v", path, failed)
		}
	}
	b.want(http.StatusOK, "PUT", "/cookies/www.Example.com", jar, nil)
	var stored []Cookies
	b.want(http.StatusOK, "GET", "/cookies", nil, &stored)
	if len(stored) != 1 || stored[0].Site != "example.com" || stored[0].LastOKAt != nil {
		t.Errorf("stored: %+v", stored)
	}
	path := filepath.Join(w.config, cookieFolder, "example.com.txt")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v, %v", info, err)
	}
	if strings.Contains(w.export(), "secret") {
		t.Error("the export holds a secret")
	}
	b.want(http.StatusOK, "DELETE", "/cookies/example.com", nil, nil)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the deleted cookies are still there: %v", err)
	}
}
