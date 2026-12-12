package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const classroomConnectedHTML = `<!doctype html>
<html lang="ru">
<meta charset="utf-8">
<title>Google Classroom подключён</title>
<p>Google Classroom подключён. Можно закрыть это окно.</p>
<a href="/classroom">Открыть список курсов</a>
<script>
if (typeof BroadcastChannel === "function") {
  const channel = new BroadcastChannel("study-flow-classroom");
  channel.postMessage("connected");
  channel.close();
}
window.close();
</script>
</html>`

type classroomView struct {
	Configured, Connected, ShowSubmitted bool
	Courses                              []classroomCourse
	Course                               string
	Rows                                 []classroomRow
	Hidden                               int
	Notice                               string
}

type classroomRow struct {
	ID, Title           string
	Deadline            time.Time
	PlanDeadline        time.Time
	Imported, Submitted bool
}

func (s *store) importedClassroomWork(ctx context.Context, course string) (map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT work_id, deadline FROM classroom_imports
		JOIN tasks ON tasks.id = classroom_imports.task_id WHERE course_id = ?`, course)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]time.Time)
	for rows.Next() {
		var id string
		var deadline int64
		if err := rows.Scan(&id, &deadline); err != nil {
			return nil, err
		}
		result[id] = time.Unix(deadline, 0)
	}
	return result, rows.Err()
}

func (s *store) importClassroomWork(ctx context.Context, course, work string, item task) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Claim the write before checking for prior imports from another request.
	if _, err := tx.ExecContext(ctx, "UPDATE settings SET revision = revision + 1 WHERE id = 1"); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM classroom_imports WHERE course_id = ? AND work_id = ?)", course, work).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return formError("Это задание уже в плане.")
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO tasks (title, deadline, remaining, category) VALUES (?, ?, ?, ?)", item.Title, item.Deadline.Unix(), item.Remaining, item.Category)
	if err != nil {
		return err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO classroom_imports (course_id, work_id, task_id) VALUES (?, ?, ?)", course, work, id); err != nil {
		return err
	}
	return tx.Commit()
}

func classroomLabel(value string, limit int) string {
	runes := []rune(value)
	return string(runes[:min(limit, len(runes))])
}

func (s *store) classroomCallback(w http.ResponseWriter, r *http.Request, writePage func(http.ResponseWriter, int, page)) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	c := s.classroom
	redirect, _ := url.Parse(c.Redirect)
	if r.Host != redirect.Host {
		http.Error(w, "Открой импорт из Study Flow.", http.StatusForbidden)
		return
	}
	if err := c.callback(w, r); err != nil {
		writePage(w, http.StatusBadRequest, page{Now: s.localMinute(), FormURL: "/", CalendarURL: "/?mode=calendar",
			Classroom: &classroomView{Configured: true}, Message: err.Error()})
		return
	}
	target := classroomPath
	if pending, err := r.Cookie(classroomPendingCookie); err == nil && strings.HasSuffix(pending.Value, ".popup") {
		target += "?connected=1"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *store) registerClassroom(mux *http.ServeMux, writePage func(http.ResponseWriter, int, page)) {
	c := s.classroom
	render := func(w http.ResponseWriter, view classroomView, status int, message string) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		writePage(w, status, page{Now: s.localMinute(), FormURL: "/", CalendarURL: "/?mode=calendar", Classroom: &view, Message: message})
	}
	mux.HandleFunc("GET /classroom", func(w http.ResponseWriter, r *http.Request) {
		view := classroomView{Configured: c != nil}
		if c == nil {
			render(w, view, http.StatusOK, "")
			return
		}
		redirect, _ := url.Parse(c.Redirect)
		if r.Host != redirect.Host {
			http.Redirect(w, r, redirect.Scheme+"://"+redirect.Host+classroomPath, http.StatusSeeOther)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		token := c.access(r.WithContext(ctx), false)
		view.Connected = token != ""
		if view.Connected && r.URL.Query().Get("connected") == "1" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			_, _ = w.Write([]byte(classroomConnectedHTML))
			return
		}
		if !view.Connected {
			render(w, view, http.StatusOK, "")
			return
		}
		query := r.URL.Query()
		view.Course = query.Get("course")
		view.ShowSubmitted = query.Get("submitted") == "1"
		view.Notice = query.Get("notice")
		courses, err := classroomPages[classroomCourse](c, ctx, token, "/courses", url.Values{"courseStates": {"ACTIVE"}, "studentId": {"me"}}, "courses")
		if err != nil {
			render(w, view, http.StatusBadGateway, err.Error())
			return
		}
		view.Courses = courses
		if query.Get("added") == "1" {
			view.Notice = "Задание добавлено в план."
		}
		if view.Course == "" {
			render(w, view, http.StatusOK, "")
			return
		}
		found := false
		for _, course := range courses {
			found = found || course.ID == view.Course
		}
		if !found {
			view.Course = ""
			render(w, view, http.StatusBadRequest, "Выбери один из своих курсов.")
			return
		}
		path := "/courses/" + url.PathEscape(view.Course) + "/courseWork"
		works, err := classroomPages[classroomWork](c, ctx, token, path, url.Values{"orderBy": {"dueDate asc"}}, "work")
		if err != nil {
			render(w, view, http.StatusBadGateway, err.Error())
			return
		}
		type submission struct{ CourseWorkID, State string }
		submissions, err := classroomPages[submission](c, ctx, token, path+"/-/studentSubmissions", url.Values{"userId": {"me"}}, "submissions")
		if err != nil {
			render(w, view, http.StatusBadGateway, err.Error())
			return
		}
		submitted := make(map[string]bool, len(submissions))
		for _, row := range submissions {
			submitted[row.CourseWorkID] = row.State == "TURNED_IN" || row.State == "RETURNED"
		}
		imported, err := s.importedClassroomWork(ctx, view.Course)
		if err != nil {
			render(w, view, http.StatusInternalServerError, "Не удалось прочитать список импортированных заданий.")
			return
		}
		for _, work := range works {
			done := submitted[work.ID]
			if done && !view.ShowSubmitted {
				view.Hidden++
				continue
			}
			deadline := work.deadline()
			local, exists := imported[work.ID]
			row := classroomRow{ID: work.ID, Title: work.Title, Deadline: deadline, Imported: exists, Submitted: done}
			if exists && !deadline.IsZero() && !local.Equal(deadline) {
				row.PlanDeadline = local
			}
			view.Rows = append(view.Rows, row)
		}
		render(w, view, http.StatusOK, "")
	})
	mux.HandleFunc("POST /classroom/{action}", func(w http.ResponseWriter, r *http.Request) {
		if c == nil {
			http.NotFound(w, r)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			http.Error(w, "Открой Study Flow в браузере.", http.StatusForbidden)
			return
		}
		redirect, _ := url.Parse(c.Redirect)
		if r.Host != redirect.Host {
			http.Error(w, "Открой импорт из Study Flow.", http.StatusForbidden)
			return
		}
		switch r.PathValue("action") {
		case "connect":
			if err := c.start(w, r); err != nil {
				render(w, classroomView{Configured: true}, http.StatusInternalServerError, "Не удалось начать подключение.")
			}
		case "disconnect":
			if err := c.disconnect(); err != nil {
				render(w, classroomView{Configured: true, Connected: true}, http.StatusInternalServerError, "Не удалось удалить сохранённое подключение.")
				return
			}
			classroomCookie(w, classroomSessionCookie, "", -1)
			classroomCookie(w, classroomPendingCookie, "", -1)
			http.Redirect(w, r, classroomPath, http.StatusSeeOther)
		case "import":
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()
			r = r.WithContext(ctx)
			token := c.access(r, false)
			if token == "" {
				http.Redirect(w, r, classroomPath, http.StatusSeeOther)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Не удалось прочитать форму.", http.StatusBadRequest)
				return
			}
			course, work := r.PostForm.Get("course"), r.PostForm.Get("work")
			back := url.Values{"course": {course}}
			if r.PostForm.Get("submitted") == "1" {
				back.Set("submitted", "1")
			}
			// Error redirects retain the selected course and use a fixed, escaped message.
			if err := s.importClassroomAssignment(r, c, token, course, work); err != nil {
				var invalid formError
				message := "Не удалось сохранить задание."
				if errors.As(err, &invalid) {
					message = err.Error()
				}
				back.Set("notice", message)
			} else {
				back.Set("added", "1")
			}
			http.Redirect(w, r, classroomPath+"?"+back.Encode(), http.StatusSeeOther)
		default:
			http.NotFound(w, r)
		}
	})
}

func (s *store) importClassroomAssignment(r *http.Request, c *classroomClient, token, course, work string) error {
	minutes, err := strconv.Atoi(r.PostForm.Get("minutes"))
	if err != nil || minutes < 1 || minutes > 100000 {
		return formError("Укажи от 1 до 100 000 минут.")
	}
	if !classroomID(course) || !classroomID(work) {
		return formError("Выбери задание из списка Classroom.")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	path := "/courses/" + url.PathEscape(course)
	var detail classroomWork
	if err := c.get(ctx, token, path+"/courseWork/"+url.PathEscape(work), nil, &detail); err != nil {
		return err
	}
	var source classroomCourse
	if err := c.get(ctx, token, path, nil, &source); err != nil {
		return err
	}
	deadline := detail.deadline()
	if deadline.IsZero() {
		var err error
		deadline, err = parseDate(r.PostForm.Get("deadline"))
		if err != nil {
			return err
		}
	}
	if detail.ID != work || source.ID != course || detail.Title == "" {
		return formError("Google вернул неполные данные о задании.")
	}
	if deadline.Year() < 1 || deadline.Year() > 9999 {
		return formError("Дедлайн задания вне поддерживаемого диапазона.")
	}
	return s.importClassroomWork(ctx, course, work, task{Title: classroomLabel(detail.Title, 120), Category: classroomLabel(source.Name, 80), Deadline: deadline, Remaining: minutes})
}

func classroomID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char == '_' || char == '-') {
			return false
		}
	}
	return true
}
