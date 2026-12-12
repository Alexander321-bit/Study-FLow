package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type classroomTransport func(*http.Request) (*http.Response, error)

func (call classroomTransport) RoundTrip(r *http.Request) (*http.Response, error) { return call(r) }

func TestClassroomConnectAndImport(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "classroom.db"), false)
	const origin = "http://127.0.0.1:8080"
	var challenge string
	calls := 0
	s.classroom = &classroomClient{ID: "test-id", Secret: "test-secret", Redirect: origin,
		http: &http.Client{Transport: classroomTransport(func(r *http.Request) (*http.Response, error) {
			body := ""
			switch r.URL.Path {
			case "/token":
				if err := r.ParseForm(); err != nil {
					t.Fatal(err)
				}
				digest := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
				if r.PostForm.Get("redirect_uri") != origin || base64.RawURLEncoding.EncodeToString(digest[:]) != challenge {
					t.Fatal("wrong OAuth exchange")
				}
				calls++
				body = `{"access_token":"fake-token","expires_in":3600}`
			case "/v1/courses":
				if r.URL.Query().Get("studentId") != "me" {
					t.Fatal("not filtered to own courses")
				}
				if r.URL.Query().Get("pageToken") == "" {
					body = `{"nextPageToken":"next"}`
				} else {
					body = `{"courses":[{"id":"12","name":"Математика"}]}`
				}
			case "/v1/courses/12":
				body = `{"id":"12","name":"Математика"}`
			case "/v1/courses/12/courseWork":
				body = `{"courseWork":[{"id":"34","title":"Сдать работу","dueDate":{"year":2027,"month":2,"day":3},"dueTime":{"hours":20}},{"id":"56","title":"Готовая работа"},{"id":"78","title":"Без срока"}]}`
			case "/v1/courses/12/courseWork/34":
				body = `{"id":"34","title":"Сдать работу","dueDate":{"year":2027,"month":2,"day":3},"dueTime":{"hours":20}}`
			case "/v1/courses/12/courseWork/78":
				body = `{"id":"78","title":"Без срока"}`
			case "/v1/courses/12/courseWork/-/studentSubmissions":
				if r.URL.Query().Get("userId") != "me" {
					t.Fatal("not filtered to own submissions")
				}
				body = `{"studentSubmissions":[{"courseWorkId":"56","state":"TURNED_IN"}]}`
			default:
				t.Fatalf("unexpected Google request: %s", r.URL)
			}
			if r.URL.Host == "classroom.googleapis.com" && r.Header.Get("Authorization") != "Bearer fake-token" {
				t.Fatal("missing bearer token")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}
	h := s.handler()
	send := func(method, path string, cookie *http.Cookie, fields url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, origin+path, strings.NewReader(fields.Encode()))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	start := send("POST", "/classroom/connect", nil, nil)
	link, err := url.Parse(start.Header().Get("Location"))
	if err != nil || start.Code != 303 || link.Host != "accounts.google.com" {
		t.Fatalf("bad connect result: %d %v", start.Code, link)
	}
	challenge = link.Query().Get("code_challenge")
	pending := start.Result().Cookies()[0]
	if pending.Path != "/" || !pending.HttpOnly {
		t.Fatal("OAuth callback cookie must be available on the loopback route only through HTTP")
	}
	bad := send("GET", "/?code=callback&state=wrong", pending, nil)
	if bad.Code != 400 || calls != 0 {
		t.Fatal("incorrect OAuth state was accepted")
	}
	callback := send("GET", "/?code=callback&state="+link.Query().Get("state"), pending, nil)
	if callback.Code != 303 || callback.Header().Get("Location") != classroomPath || calls != 1 {
		t.Fatalf("bad OAuth callback: %d %s", callback.Code, callback.Body.String())
	}
	var session *http.Cookie
	for _, cookie := range callback.Result().Cookies() {
		if cookie.Name == classroomSessionCookie {
			session = cookie
		}
	}
	if session == nil {
		t.Fatal("missing session cookie")
	}
	list := send("GET", "/classroom?course=12", session, nil)
	expectPreviewResponse(t, list, 200, "Математика", "Сдать работу", "Сданных заданий скрыто · 1", "Без срока")
	if strings.Contains(list.Body.String(), "Готовая работа") {
		t.Fatal("submitted assignment shown by default")
	}
	expectPreviewResponse(t, send("GET", "/classroom?course=12&submitted=1", session, nil), 200, "Готовая работа")
	fields := url.Values{"course": {"12"}, "work": {"34"}, "minutes": {"90"}}
	for i := 0; i < 2; i++ {
		response := send("POST", "/classroom/import", session, fields)
		if response.Code != 303 {
			t.Fatalf("import status %d: %s", response.Code, response.Body.String())
		}
	}
	state := testSnapshot(t, s)
	if len(state.tasks) != 1 || state.tasks[0].Remaining != 90 || state.tasks[0].Category != "Математика" ||
		state.tasks[0].Deadline.UTC().Format("2006-01-02 15:04") != "2027-02-03 20:00" || state.revision != 1 {
		t.Fatalf("unexpected state after duplicate import: %+v", state.tasks)
	}
	expectPreviewResponse(t, send("GET", "/classroom?course=12", session, nil), 200, "Уже в плане")
	fields.Set("work", "78")
	send("POST", "/classroom/import", session, fields)
	if state := testSnapshot(t, s); len(state.tasks) != 1 {
		t.Fatal("assignment without a deadline imported without a local date")
	}
	fields.Set("deadline", "05/02/2027 20:00")
	send("POST", "/classroom/import", session, fields)
	if state := testSnapshot(t, s); len(state.tasks) != 2 {
		t.Fatal("assignment with a local deadline was not imported")
	}
	send("POST", "/classroom/disconnect", session, nil)
	expectPreviewResponse(t, send("GET", "/classroom?course=12", session, nil), 200, "Подключить Google Classroom")

	start = send("POST", "/classroom/connect?popup=1", nil, nil)
	link, err = url.Parse(start.Header().Get("Location"))
	if err != nil || start.Code != 303 || link.Host != "accounts.google.com" {
		t.Fatalf("bad popup connect result: %d %v", start.Code, link)
	}
	challenge = link.Query().Get("code_challenge")
	pending = start.Result().Cookies()[0]
	callback = send("GET", "/?code=callback&state="+link.Query().Get("state"), pending, nil)
	target := callback.Header().Get("Location")
	if callback.Code != 303 || target != "/classroom?connected=1" || calls != 2 {
		t.Fatalf("bad popup callback: %d %q", callback.Code, target)
	}
	session = nil
	for _, cookie := range callback.Result().Cookies() {
		if cookie.Name == classroomSessionCookie {
			session = cookie
		}
	}
	if session == nil {
		t.Fatal("missing popup session cookie")
	}
	expectPreviewResponse(t, send("GET", target, session, nil), 200, "Google Classroom подключён", "window.close()")
	expectPreviewResponse(t, send("GET", classroomPath, session, nil), 200, "Математика")
}

func TestSavedGoogleSessionIsPrivateAndDisconnectRemovesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials", "google-token.json")
	client := &classroomClient{tokenPath: path}
	if err := client.saveSession("refresh-value", "session-value"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("token file mode = %o, want 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved savedGoogleSession
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Refresh != "refresh-value" || saved.Session != "session-value" {
		t.Fatal("saved OAuth session did not round-trip")
	}
	client.session, client.token.Refresh = saved.Session, saved.Refresh
	if err := client.disconnect(); err != nil {
		t.Fatal(err)
	}
	if client.session != "" || client.token.Refresh != "" {
		t.Fatal("disconnect left the OAuth session in memory")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("saved OAuth session remains after disconnect: %v", err)
	}
}
