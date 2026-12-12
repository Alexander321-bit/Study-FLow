package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const classroomPath = "/classroom"
const classroomAPI = "https://classroom.googleapis.com/v1"
const classroomSessionCookie = "study_flow_classroom"
const classroomPendingCookie = "study_flow_google_pending"

type classroomClient struct {
	ID, Secret, Redirect string
	http                 *http.Client
	mu                   sync.Mutex
	session              string
	token                googleToken
	tokenPath            string
}

type googleToken struct {
	Access   string `json:"access_token"`
	Refresh  string `json:"refresh_token"`
	Lifetime int    `json:"expires_in"`
	expires  time.Time
}

type savedGoogleSession struct {
	Refresh string `json:"refresh_token"`
	Session string `json:"session"`
}

type classroomCourse struct {
	ID, Name string
}

type classroomWork struct {
	ID, Title string
	DueDate   *struct{ Year, Month, Day int }
	DueTime   *struct{ Hours, Minutes int }
}

func (work classroomWork) deadline() time.Time {
	if work.DueDate == nil {
		return time.Time{}
	}
	hour, minute := 23, 59
	if work.DueTime != nil {
		hour, minute = work.DueTime.Hours, work.DueTime.Minutes
	}
	d := work.DueDate
	return time.Date(d.Year, time.Month(d.Month), d.Day, hour, minute, 0, 0, time.UTC).In(time.Local)
}

func loadClassroomClient(path string, port int) (*classroomClient, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config struct {
		Installed struct {
			ID     string `json:"client_id"`
			Secret string `json:"client_secret"`
		}
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, errors.New("не удалось прочитать файл настроек Google")
	}
	if config.Installed.ID == "" || config.Installed.Secret == "" {
		return nil, errors.New("требуется файл OAuth-клиента Google типа Desktop app")
	}
	// Google redirects back to the app's existing loopback listener.
	tokenPath := filepath.Join(filepath.Dir(path), "study-flow-google-token.json")
	c := &classroomClient{ID: config.Installed.ID, Secret: config.Installed.Secret, tokenPath: tokenPath,
		Redirect: fmt.Sprintf("http://127.0.0.1:%d", port),
		http: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{Proxy: nil}}}
	if tokenPath != "" {
		var saved savedGoogleSession
		if data, err := os.ReadFile(tokenPath); err == nil && json.Unmarshal(data, &saved) == nil && saved.Refresh != "" && saved.Session != "" {
			c.token.Refresh = saved.Refresh
			c.session = saved.Session
		}
	}
	return c, nil
}

func (c *classroomClient) saveSession(refresh, session string) error {
	if c.tokenPath == "" || refresh == "" || session == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.tokenPath), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(savedGoogleSession{Refresh: refresh, Session: session})
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(c.tokenPath), ".google-token-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(name, c.tokenPath)
}

func (c *classroomClient) disconnect() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokenPath != "" {
		if err := os.Remove(c.tokenPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	c.session, c.token = "", googleToken{}
	return nil
}

func classroomNonce() (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(random[:]), nil
}

func classroomCookie(w http.ResponseWriter, name, value string, maxAge int) {
	path := classroomPath
	if name == classroomPendingCookie {
		path = "/"
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}

func (c *classroomClient) start(w http.ResponseWriter, r *http.Request) error {
	state, err := classroomNonce()
	if err != nil {
		return err
	}
	verifier, err := classroomNonce()
	if err != nil {
		return err
	}
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id": {c.ID}, "redirect_uri": {c.Redirect}, "response_type": {"code"}, "state": {state},
		"access_type": {"offline"}, "prompt": {"select_account consent"},
		"scope":          {"https://www.googleapis.com/auth/classroom.courses.readonly https://www.googleapis.com/auth/classroom.coursework.me.readonly"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
	pending := state + "." + verifier
	if r.URL.Query().Get("popup") == "1" {
		pending += ".popup"
	}
	classroomCookie(w, classroomPendingCookie, pending, 600)
	http.Redirect(w, r, "https://accounts.google.com/o/oauth2/v2/auth?"+q.Encode(), http.StatusSeeOther)
	return nil
}

func (c *classroomClient) callback(w http.ResponseWriter, r *http.Request) error {
	cookie, err := r.Cookie(classroomPendingCookie)
	if err != nil {
		return formError("Начни подключение Google Classroom заново.")
	}
	state, verifier, valid := strings.Cut(strings.TrimSuffix(cookie.Value, ".popup"), ".")
	q := r.URL.Query()
	if !valid || state == "" || q.Get("state") != state {
		return formError("Начни подключение Google Classroom заново.")
	}
	classroomCookie(w, classroomPendingCookie, "", -1)
	if q.Get("code") == "" {
		return formError("Google не предоставил доступ. Проверь разрешения аккаунта и попробуй снова.")
	}
	fields := url.Values{"redirect_uri": {c.Redirect},
		"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "code_verifier": {verifier}}
	token, err := c.exchange(r.Context(), fields)
	if err != nil {
		return err
	}
	session, err := classroomNonce()
	if err != nil {
		return err
	}
	if token.Refresh == "" && c.tokenPath != "" {
		return formError("Google не выдал разрешение для сохранения входа. Отключи доступ Study Flow в аккаунте Google и подключись снова.")
	}
	c.mu.Lock()
	c.session, c.token = session, token
	c.mu.Unlock()
	if err := c.saveSession(token.Refresh, session); err != nil {
		return formError("Не удалось сохранить подключение Google. Проверь права на папку настроек.")
	}
	classroomCookie(w, classroomSessionCookie, session, 0)
	return nil
}

func (c *classroomClient) exchange(ctx context.Context, fields url.Values) (googleToken, error) {
	fields.Set("client_id", c.ID)
	fields.Set("client_secret", c.Secret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(fields.Encode()))
	if err != nil {
		return googleToken{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var token googleToken
	if err := c.readJSON(req, &token); err != nil {
		return googleToken{}, err
	}
	if token.Access == "" || token.Lifetime <= 0 {
		return googleToken{}, formError("Google не выдал действующий доступ.")
	}
	token.expires = time.Now().Add(time.Duration(token.Lifetime) * time.Second)
	return token, nil
}

func (c *classroomClient) access(r *http.Request, disconnect bool) string {
	cookie, err := r.Cookie(classroomSessionCookie)
	if err != nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cookie.Value == "" || cookie.Value != c.session {
		return ""
	}
	if disconnect {
		c.session, c.token = "", googleToken{}
		return ""
	}
	if !time.Now().Before(c.token.expires) {
		if c.token.Refresh == "" {
			return ""
		}
		token, err := c.exchange(r.Context(), url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.token.Refresh}})
		if err != nil {
			return ""
		}
		if token.Refresh == "" {
			token.Refresh = c.token.Refresh
		}
		if token.Refresh != c.token.Refresh {
			if err := c.saveSession(token.Refresh, c.session); err != nil {
				return ""
			}
		}
		c.token = token
	}
	return c.token.Access
}

func (c *classroomClient) readJSON(req *http.Request, target any) error {
	resp, err := c.http.Do(req)
	if err != nil {
		return formError("Не удалось связаться с Google. Попробуй обновить страницу.")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return formError("Доступ Google истёк. Отключи аккаунт и подключи его снова.")
	case http.StatusForbidden:
		return formError("Google не разрешил доступ. Проверь настройки приложения и ограничения учебного аккаунта.")
	case http.StatusNotFound:
		return formError("Этот курс или задание больше недоступны.")
	case http.StatusTooManyRequests:
		return formError("Google ограничил частоту запросов. Попробуй чуть позже.")
	default:
		return formError("Google не смог обработать запрос. Попробуй ещё раз.")
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(target); err != nil {
		return formError("Не удалось прочитать ответ Google Classroom.")
	}
	return nil
}

func (c *classroomClient) get(ctx context.Context, token, path string, q url.Values, dst any) error {
	endpoint := classroomAPI + path
	if len(q) != 0 {
		endpoint += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return c.readJSON(req, dst)
}

func classroomPages[T any](c *classroomClient, ctx context.Context, token, path string, q url.Values, field string) ([]T, error) {
	var items []T
	for page := 0; page < 100; page++ {
		var response struct {
			NextPageToken                           string
			Courses, CourseWork, StudentSubmissions []T
		}
		if err := c.get(ctx, token, path, q, &response); err != nil {
			return nil, err
		}
		switch field {
		case "courses":
			items = append(items, response.Courses...)
		case "work":
			items = append(items, response.CourseWork...)
		case "submissions":
			items = append(items, response.StudentSubmissions...)
		}
		if response.NextPageToken == "" {
			return items, nil
		}
		q.Set("pageToken", response.NextPageToken)
	}
	return nil, formError("Слишком много результатов от Google Classroom.")
}
