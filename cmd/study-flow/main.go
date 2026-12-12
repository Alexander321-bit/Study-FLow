package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

//go:embed web/index.html
var indexHTML string

const (
	dateOnly  = "02/01/2006"
	dateInput = dateOnly + " 15:04"
)

type page struct {
	Classroom      *classroomView
	Now            time.Time
	Windows        []interval
	History        []block
	Schedule       scheduleView
	Calendar       *calendarView
	Editor         *calendarEditor
	ActiveTasks    []outcome
	CompletedTasks []task
	Revision       int64
	Message        string
	ChangeURL      string
	FormURL        string
	CalendarURL    string
	AddTask        taskDraft
	AddWindow      windowDraft
	EditTask       taskDraft
	EditWindow     windowDraft
	FailedEditID   int
	FailedAction   string
	Weekly         []weeklyRuleView
	NewWeekly      weeklyDraft
	NewWeeklyOpen  bool
	WeeklyMessage  string
	Pins           []pinStatus
	HasPinIssues   bool
	DeficitReasons map[int]deficitReason
	Preview        previewDraft
	PreviewURL     string
	Report         *weeklyReport
	ReportDate     string
}

type taskDraft struct {
	Title, Category, Deadline, Minutes string
	Message                            string
}

func parseDate(value string) (time.Time, error) {
	date, err := time.ParseInLocation(dateInput, value, time.Local)
	if err != nil || date.Format(dateInput) != value || date.Year() < 1 {
		return time.Time{}, formError("Укажи корректные дату и время в формате ДД/ММ/ГГГГ ЧЧ:ММ")
	}
	return date, nil
}

type formError string

func (e formError) Error() string { return string(e) }

type change struct {
	action    string
	now       time.Time
	task      task
	window    interval
	weekly    weeklyRule
	exception weeklyException
	pin       pinSelection
	pinID     int
}

func parseInterval(form url.Values, id int) (interval, error) {
	start, err := parseDate(form.Get("start"))
	if err != nil {
		return interval{}, err
	}
	end, err := parseDate(form.Get("end"))
	if err != nil {
		return interval{}, err
	}
	if !start.Before(end) {
		return interval{}, formError("Конец интервала должен быть позже начала")
	}
	return interval{id, start, end}, nil
}

func parseChange(form url.Values) (change, error) {
	edit := change{action: form.Get("action")}
	var id int
	if form.Has("id") {
		var err error
		id, err = strconv.Atoi(form.Get("id"))
		if err != nil || id <= 0 {
			return change{}, formError("Некорректный идентификатор записи")
		}
	}
	switch edit.action {
	case "complete", "pin-block":
		if value := form.Get("plan_now"); value != "" {
			unix, err := strconv.ParseInt(value, 10, 64)
			if err != nil || unix%60 != 0 {
				return change{}, errStale
			}
			edit.now = time.Unix(unix, 0)
		}
		if edit.action == "pin-block" {
			taskID, taskErr := strconv.Atoi(form.Get("task_id"))
			start, startErr := strconv.ParseInt(form.Get("block_start"), 10, 64)
			end, endErr := strconv.ParseInt(form.Get("block_end"), 10, 64)
			if taskErr != nil || startErr != nil || endErr != nil || taskID <= 0 || end <= start {
				return change{}, formError("Выбери корректный блок расписания")
			}
			edit.pin = pinSelection{TaskID: taskID, Start: start, End: end}
		}
	case "unpin-block":
		edit.pinID = id
	case "save-task":
		title := strings.TrimSpace(form.Get("title"))
		if title == "" || len([]rune(title)) > 120 {
			return change{}, formError("Укажи название длиной от 1 до 120 символов")
		}
		category := strings.TrimSpace(form.Get("category"))
		if len([]rune(category)) > 80 {
			return change{}, formError("Категория должна быть не длиннее 80 символов")
		}
		deadline, err := parseDate(form.Get("deadline"))
		if err != nil {
			return change{}, err
		}
		minutes, err := strconv.Atoi(form.Get("minutes"))
		if err != nil || minutes < 0 || minutes > 100000 {
			return change{}, formError("Укажи целое число минут от 0 до 100 000")
		}
		edit.task = task{ID: id, Title: title, Deadline: deadline, Remaining: minutes, Category: category}
	case "remove-task":
		edit.task.ID = id
	case "save-window":
		window, err := parseInterval(form, id)
		if err != nil {
			return change{}, err
		}
		edit.window = window
	case "remove-window":
		edit.window.ID = id
	case "save-weekly":
		rule, err := parseWeeklyRule(form, id)
		if err != nil {
			return change{}, err
		}
		edit.weekly = rule
	case "remove-weekly":
		edit.weekly.ID = id
	case "move-occurrence", "skip-occurrence", "restore-occurrence":
		date, err := parseWeeklyDateInput(form.Get("occurrence_date"))
		if err != nil {
			return change{}, err
		}
		edit.exception.occurrenceKey = occurrenceKey{id, date.Format(calendarDate)}
		if edit.action == "move-occurrence" {
			window, err := parseInterval(form, 0)
			if err != nil {
				return change{}, err
			}
			edit.exception.Window = window
		}
	default:
		return change{}, formError("Неизвестное действие")
	}
	return edit, nil
}

func (s *store) handler() http.Handler {
	view := template.Must(template.New("index").Funcs(template.FuncMap{
		"input": func(t time.Time) string { return t.Format(dateInput) },
		"day": func(t time.Time) string {
			days := [...]string{"Воскресенье", "Понедельник", "Вторник", "Среда", "Четверг", "Пятница", "Суббота"}
			return days[t.Weekday()] + ", " + t.Format(dateOnly)
		},
		"date": func(t time.Time) string {
			days := [...]string{"вс", "пн", "вт", "ср", "чт", "пт", "сб"}
			return days[t.Weekday()] + ", " + t.Format(dateInput)
		},
		"span": func(b block) string {
			endFormat := "15:04"
			if b.Start.Format("2006-01-02") != b.End.Format("2006-01-02") {
				endFormat = dateInput
			}
			return b.Start.Format(dateInput) + "–" + b.End.Format(endFormat)
		},
		"dailySpan":    dailySpan,
		"taskFields":   func(row outcome) taskDraft { return taskFields(row.task) },
		"windowFields": windowFields,
		"weeklyURL":    weeklyFormURL,
		"civilDate":    showCivilDate,
	}).Parse(indexHTML))

	storageError := func(w http.ResponseWriter, err error) {
		log.Printf("SQLite: %v", err)
		http.Error(w, "Не удалось обратиться к базе данных", http.StatusInternalServerError)
	}
	writePage := func(w http.ResponseWriter, status int, data page) {
		var buffer bytes.Buffer
		if err := view.Execute(&buffer, data); err != nil {
			log.Print(err)
			http.Error(w, "Ошибка отображения страницы", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_, _ = buffer.WriteTo(w)
	}

	render := func(w http.ResponseWriter, r *http.Request, status int, message string) {
		state, err := s.snapshot(r.Context())
		if err != nil {
			storageError(w, err)
			return
		}
		selection := parseSchedule(r.URL.Query())
		formView, calendarMode := selection, selection
		formView.calendar, calendarMode.calendar = false, true
		if formView.day != nil {
			monday := weekStart(*formView.day)
			formView.day, formView.week = nil, &monday
		}
		plan := state.plan()
		data := page{
			Now: state.now, Windows: state.windows, History: state.recentBlocks, CompletedTasks: state.recentTasks,
			Revision: state.revision, Message: message, ChangeURL: selection.url("/change"),
			FormURL: formView.url("/"), CalendarURL: calendarMode.url("/"),
		}
		for _, result := range plan.Outcomes {
			if result.Remaining > 0 {
				data.ActiveTasks = append(data.ActiveTasks, result)
			}
		}
		if selection.calendar {
			first, days := calendarRange(selection, state.now)
			occurrences := state.occurrences(first, first.AddDate(0, 0, days))
			windows := state.windows
			if len(occurrences) > 0 {
				windows = append([]interval(nil), windows...)
				for _, occurrence := range occurrences {
					windows = append(windows, occurrence.Window)
				}
			}
			calendar := buildCalendar(selection, state.now, data.ActiveTasks, windows)
			calendar.markRecurring(occurrences)
			data.Calendar = &calendar
			if r.Method == http.MethodPost && message != "" && r.PostForm.Get("action") != "remove-task" {
				data.Editor = calendarFormFromPost(r.PostForm, message)
				data.Message = ""
			} else {
				editor, err := openCalendarEditor(r.URL.Query(), state)
				if err != nil {
					data.Message = err.Error()
					status = http.StatusBadRequest
					if errors.Is(err, errNoTask) || errors.Is(err, errNoWindow) {
						status = http.StatusNotFound
					}
				}
				data.Editor = editor
			}
		} else {
			data.Schedule = selection.view(state.now, plan.Blocks)
			data.DeficitReasons = plan.deficitReasons(state.now)
			data.PreviewURL = selection.url("/preview") + "#plan-preview"
			if r.URL.Path == "/preview" {
				draft, err := previewPlan(state, plan, r.PostForm)
				if err != nil {
					draft.Message = err.Error()
					status = http.StatusBadRequest
					if errors.Is(err, errStale) {
						status = http.StatusConflict
					}
				}
				data.Preview = draft
			}
			data.Pins = plan.Pins
			for _, pin := range data.Pins {
				if pin.Issue != "" {
					data.HasPinIssues = true
					break
				}
			}
			prepareWeeklyForms(&data, state, r, message)
			if weeklyAction(r.PostForm.Get("action")) && message != "" {
				data.WeeklyMessage, data.Message = message, ""
			}
		}
		form := r.PostForm
		if !selection.calendar && message != "" {
			id, _ := strconv.Atoi(form.Get("id"))
			if id > 0 || !form.Has("id") {
				data.FailedEditID = id
				switch form.Get("action") {
				case "save-task":
					data.FailedAction = "save-task"
					data.EditTask = taskDraft{Title: form.Get("title"), Category: form.Get("category"),
						Deadline: form.Get("deadline"), Minutes: form.Get("minutes"), Message: message}
					if id == 0 {
						data.AddTask = data.EditTask
						data.Message = ""
					}
				case "save-window":
					data.FailedAction = "save-window"
					data.EditWindow = windowDraft{Start: form.Get("start"), End: form.Get("end")}
					if id == 0 {
						data.AddWindow = data.EditWindow
					}
				}
			}
		}
		writePage(w, status, data)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if s.classroom != nil && r.URL.Query().Has("state") {
			s.classroomCallback(w, r, writePage)
			return
		}
		render(w, r, http.StatusOK, "")
	})
	mux.HandleFunc("GET /report", func(w http.ResponseWriter, r *http.Request) {
		data := page{FormURL: "/", CalendarURL: "/?mode=calendar"}
		status := http.StatusOK
		var selected *time.Time
		if value := r.URL.Query().Get("date"); value != "" {
			date, err := parseWeeklyDateInput(value)
			if err != nil {
				status, data.Message = http.StatusBadRequest, err.Error()
			} else {
				selected = &date
			}
		}
		report, err := s.weeklyReport(r.Context(), selected)
		if err != nil {
			storageError(w, err)
			return
		}
		data.Now, data.Report, data.ReportDate = report.Now, &report, report.First.Format(dateOnly)
		if selected != nil {
			data.ReportDate = selected.Format(dateOnly)
		}
		writePage(w, status, data)
	})
	handleForm := func(w http.ResponseWriter, r *http.Request) {
		// Accept local browser forms, including older browsers without the header.
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			http.Error(w, "Запрос должен исходить со страницы Study Flow", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Не удалось прочитать форму", http.StatusBadRequest)
			return
		}
		selection := parseSchedule(r.URL.Query())
		if r.URL.Path == "/preview" {
			if selection.calendar {
				http.Error(w, "Пробный расчёт доступен в режиме «Форма».", http.StatusForbidden)
				return
			}
			render(w, r, http.StatusOK, "")
			return
		}
		action := r.PostForm.Get("action")
		if selection.calendar && action != "save-task" && action != "save-window" && action != "remove-task" {
			http.Error(w, "Это действие доступно в режиме «Форма».", http.StatusForbidden)
			return
		}
		revision, err := strconv.ParseInt(r.PostForm.Get("revision"), 10, 64)
		if err != nil || revision < 0 {
			render(w, r, http.StatusConflict, errStale.Error())
			return
		}
		edit, err := parseChange(r.PostForm)
		if err == nil && selection.calendar && action == "save-window" && edit.window.ID == 0 {
			err = validateCalendarWindow(r.PostForm.Get("slot"), edit.window)
		}
		if err == nil {
			err = s.apply(r.Context(), revision, edit)
		}
		var invalid formError
		switch {
		case errors.Is(err, errStale):
			render(w, r, http.StatusConflict, err.Error())
			return
		case errors.As(err, &invalid):
			render(w, r, http.StatusBadRequest, err.Error())
			return
		case err != nil:
			storageError(w, err)
			return
		}
		target := selection.url("/")
		if weeklyAction(action) {
			target += "#weekly-windows"
		}
		if selection.calendar && action != "remove-task" {
			date := edit.task.Deadline
			if action == "save-window" {
				date = edit.window.Start
			}
			target = calendarPeriodURL(civilDay(date), selection.today || selection.day != nil) + "#" + calendarSlotID(date)
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
	mux.HandleFunc("POST /change", handleForm)
	mux.HandleFunc("POST /preview", handleForm)
	s.registerClassroom(mux, writePage)
	return mux
}

const defaultDatabasePath = "my-plan.db"

func main() {
	port := flag.Int("port", 8080, "локальный порт сервера")
	host := flag.String("host", "127.0.0.1", "адрес прослушивания сервера")
	dbPath := flag.String("db", defaultDatabasePath, "путь к личной базе SQLite")
	flag.Parse()
	if *port < 1 || *port > 65535 {
		log.Fatal("Порт должен быть в диапазоне 1–65535")
	}
	if strings.TrimSpace(*host) == "" {
		log.Fatal("Адрес прослушивания не может быть пустым")
	}
	s, err := openStore(context.Background(), *dbPath)
	if err != nil {
		log.Fatalf("Не удалось открыть базу %q: %v", *dbPath, err)
	}
	s.classroom, err = loadClassroomClient(os.Getenv("STUDY_FLOW_GOOGLE_CREDENTIALS"), *port)
	if err != nil {
		log.Printf("Google Classroom: %v", err)
	}
	server := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", *host, *port),
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	log.Printf("Study Flow — http://%s", server.Addr)
	err = server.ListenAndServe()
	if closeErr := s.db.Close(); closeErr != nil {
		log.Printf("SQLite: %v", closeErr)
	}
	log.Fatal(err)
}
