// Package common содержит небольшие помощники, общие для всех сервисов.
package common

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"
)

// StreamBookingEvents — имя Redis Stream, через который booking-service
// сообщает notification-service о новых записях.
const StreamBookingEvents = "booking_events"

// Env возвращает переменную окружения или значение по умолчанию.
func Env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// JSON отправляет ответ в формате JSON.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Error отправляет ошибку в формате {"error": "..."}.
func Error(w http.ResponseWriter, status int, msg string) {
	JSON(w, status, map[string]string{"error": msg})
}

// Decode читает JSON из тела запроса. При ошибке сам отвечает 400.
func Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		Error(w, http.StatusBadRequest, "некорректный JSON: "+err.Error())
		return false
	}
	return true
}

// UserID возвращает ID пользователя, который шлюз положил в заголовок X-User-ID.
func UserID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.Header.Get("X-User-ID"), 10, 64)
	return id, err == nil && id > 0
}

// RequireUser отвечает 401, если запрос пришёл без пользователя.
func RequireUser(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := UserID(r)
	if !ok {
		Error(w, http.StatusUnauthorized, "требуется авторизация")
	}
	return id, ok
}

// RequireAdmin отвечает 403, если роль пользователя не admin.
func RequireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-User-Role") != "admin" {
		Error(w, http.StatusForbidden, "доступно только администратору")
		return false
	}
	return true
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (s *statusWriter) WriteHeader(c int) {
	s.code = c
	s.ResponseWriter.WriteHeader(c)
}

func logging(name string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, code: 200}
		next.ServeHTTP(sw, r)
		log.Printf("[%s] %s %s -> %d (%s)", name, r.Method, r.URL.Path, sw.code, time.Since(start).Round(time.Millisecond))
	})
}

// Run добавляет /health, включает логирование и запускает HTTP-сервер.
func Run(name string, mux *http.ServeMux) {
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		JSON(w, http.StatusOK, map[string]string{"service": name, "status": "ok"})
	})
	addr := ":" + Env("PORT", "8080")
	srv := &http.Server{Addr: addr, Handler: logging(name, mux), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("[%s] запущен на %s", name, addr)
	log.Fatal(srv.ListenAndServe())
}

// Retry повторяет fn, пока база данных не станет доступной (до ~2 минут).
func Retry(name string, fn func() error) {
	const tries = 60
	for i := 1; i <= tries; i++ {
		err := fn()
		if err == nil {
			return
		}
		log.Printf("[%s] ожидание подключения (%d/%d): %v", name, i, tries, err)
		time.Sleep(2 * time.Second)
	}
	log.Fatalf("[%s] не удалось подключиться к базе данных", name)
}
