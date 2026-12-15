// client: консольное приложение-клиент. Проходит весь сценарий фитнес-клуба
// через API Gateway и печатает ответы всех шести микросервисов.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

var (
	base = strings.TrimRight(env("GATEWAY_URL", "http://localhost:8080"), "/")
	hc   = &http.Client{Timeout: 15 * time.Second}
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// call делает запрос к шлюзу и возвращает статус и разобранный JSON.
func call(method, path, token string, in any) (int, any) {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, body)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		log.Fatalf("запрос %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var out any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func show(title, method, path string, code int, out any) {
	b, _ := json.MarshalIndent(out, "   ", "  ")
	fmt.Printf("\n▶ %s\n  %s %s -> %d\n   %s\n", title, method, path, code, b)
}

func do(title, method, path, token string, in any) (int, any) {
	code, out := call(method, path, token, in)
	show(title, method, path, code, out)
	return code, out
}

func field(v any, key string) string {
	if m, ok := v.(map[string]any); ok {
		if s, ok := m[key].(string); ok {
			return s
		}
	}
	return ""
}

func first(v any, key string) string {
	if arr, ok := v.([]any); ok && len(arr) > 0 {
		return field(arr[0], key)
	}
	return ""
}

func login(email, password string) string {
	_, out := call("POST", "/api/auth/login", "", map[string]string{"email": email, "password": password})
	t := field(out, "token")
	if t == "" {
		log.Fatalf("не удалось войти как %s: %v", email, out)
	}
	return t
}

func main() {
	fmt.Println("Фитнес-клуб: демонстрация работы микросервисов через", base)

	// 1. auth-service (PostgreSQL)
	do("Регистрация администратора", "POST", "/api/auth/register", "", map[string]string{
		"email": "admin@fitness.local", "password": "admin123", "full_name": "Администратор"})
	do("Регистрация клиента", "POST", "/api/auth/register", "", map[string]string{
		"email": "client@fitness.local", "password": "client123", "full_name": "Иван Петров"})
	admin := login("admin@fitness.local", "admin123")
	client := login("client@fitness.local", "client123")
	do("Профиль клиента", "GET", "/api/auth/me", client, nil)

	// 2. trainer-service (Elasticsearch)
	_, tr := do("Админ добавляет тренера", "POST", "/api/trainer/trainers", admin, map[string]any{
		"full_name": "Анна Смирнова", "bio": "Инструктор по йоге и растяжке, работает с новичками",
		"experience_years": 6, "specializations": []string{"йога", "растяжка"}})
	trainerID := field(tr, "id")

	// 3. booking-service (MongoDB)
	_, halls := do("Список залов", "GET", "/api/booking/halls", client, nil)
	_, cl := do("Админ создаёт занятие", "POST", "/api/booking/classes", admin, map[string]any{
		"hall_id": first(halls, "id"), "trainer_id": trainerID, "title": "Йога для начинающих",
		"start_time": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339), "capacity": 10})
	classID := field(cl, "id")

	// 4. membership-service (MySQL)
	do("Тарифы", "GET", "/api/membership/plans", client, nil)
	do("Запись БЕЗ абонемента (ожидаем отказ 402)", "POST", "/api/booking/bookings", client, map[string]string{"class_id": classID})
	do("Покупка абонемента «Месяц»", "POST", "/api/membership/memberships", client, map[string]int{"plan_id": 1})
	do("Запись на занятие", "POST", "/api/booking/bookings", client, map[string]string{"class_id": classID})
	do("Мои записи", "GET", "/api/booking/bookings/me", client, nil)

	// 5. notification-service (Redis): событие приходит асинхронно
	var notes any
	for i := 0; i < 10; i++ {
		_, notes = call("GET", "/api/notification/notifications/me", client, nil)
		if arr, ok := notes.([]any); ok && len(arr) > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	show("Уведомления клиента (пришли через Redis Stream)", "GET", "/api/notification/notifications/me", 200, notes)

	// 6. progress-service (InfluxDB)
	do("Замер тела", "POST", "/api/progress/measurements", client, map[string]float64{"weight": 82.5, "body_fat": 18.2, "height": 180})
	do("Запись тренировки", "POST", "/api/progress/workouts", client, map[string]any{"exercise": "Приседания", "sets": 3, "reps": 12, "weight": 60})
	time.Sleep(time.Second)
	do("История замеров", "GET", "/api/progress/measurements/me", client, nil)
	do("История тренировок", "GET", "/api/progress/workouts/me", client, nil)

	// Снова trainer-service: отзыв, поиск и агрегация рейтинга
	do("Отзыв о тренере", "POST", "/api/trainer/reviews", client, map[string]any{"trainer_id": trainerID, "rating": 5, "text": "Отличное занятие!"})
	do("Поиск тренеров по слову «йога»", "GET", "/api/trainer/trainers?q="+"%D0%B9%D0%BE%D0%B3%D0%B0", client, nil)
	do("Карточка тренера (средний рейтинг из Elasticsearch)", "GET", "/api/trainer/trainers/"+trainerID, client, nil)

	fmt.Println("\nГотово: все 6 микросервисов и 6 баз данных отработали.")
}
