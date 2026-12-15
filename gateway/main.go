// gateway: единая точка входа. Проверяет JWT через auth-service и
// проксирует запросы /api/<сервис>/... нужному микросервису.
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"fitness-club/internal/common"
)

// Простой фронтенд (одна HTML-страница) вшит в шлюз и отдаётся на /.
//
//go:embed web
var webFS embed.FS

var (
	proxies    = map[string]*httputil.ReverseProxy{}
	authURL    string
	httpClient = &http.Client{Timeout: 5 * time.Second}
)

func main() {
	upstreams := map[string]string{
		"auth":         common.Env("AUTH_URL", "http://auth-service:8080"),
		"membership":   common.Env("MEMBERSHIP_URL", "http://membership-service:8080"),
		"booking":      common.Env("BOOKING_URL", "http://booking-service:8080"),
		"trainer":      common.Env("TRAINER_URL", "http://trainer-service:8080"),
		"progress":     common.Env("PROGRESS_URL", "http://progress-service:8080"),
		"notification": common.Env("NOTIFICATION_URL", "http://notification-service:8080"),
	}
	authURL = upstreams["auth"]
	for name, raw := range upstreams {
		u, err := url.Parse(raw)
		if err != nil {
			log.Fatalf("[gateway] неверный адрес %s: %v", name, err)
		}
		p := httputil.NewSingleHostReverseProxy(u)
		p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("[gateway] ошибка прокси: %v", err)
			common.Error(w, http.StatusBadGateway, "сервис недоступен")
		}
		proxies[name] = p
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/", route)
	site, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("[gateway] web: %v", err)
	}
	mux.Handle("/", http.FileServer(http.FS(site)))
	common.Run("gateway", mux)
}

// route: /api/<сервис>/<путь> -> <сервис>/<путь>
func route(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/api/"), "/", 2)
	svc, rest := parts[0], "/"
	if len(parts) == 2 {
		rest += parts[1]
	}
	proxy, ok := proxies[svc]
	if !ok {
		common.Error(w, http.StatusNotFound, "неизвестный сервис: "+svc)
		return
	}

	// Заголовки с личностью пользователя ставит только шлюз.
	r.Header.Del("X-User-ID")
	r.Header.Del("X-User-Role")

	public := svc == "auth" && r.Method == http.MethodPost && (rest == "/register" || rest == "/login")
	if !public {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			common.Error(w, http.StatusUnauthorized, "нужен заголовок Authorization: Bearer <токен>")
			return
		}
		uid, role, err := checkToken(r.Header.Get("Authorization"))
		if err != nil {
			common.Error(w, http.StatusUnauthorized, "нужен корректный токен: "+err.Error())
			return
		}
		r.Header.Set("X-User-ID", uid)
		r.Header.Set("X-User-Role", role)
	}
	// Внутренний эндпоинт, наружу не отдаём.
	if svc == "membership" && strings.HasPrefix(rest, "/memberships/active") {
		common.Error(w, http.StatusForbidden, "эндпоинт только для внутренних вызовов")
		return
	}

	r.URL.Path, r.URL.RawPath = rest, ""
	proxy.ServeHTTP(w, r)
}

// checkToken спрашивает у auth-service, действителен ли токен.
func checkToken(header string) (userID, role string, err error) {
	req, _ := http.NewRequest("GET", authURL+"/validate", nil)
	req.Header.Set("Authorization", header)
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", errors.New("токен недействителен или истёк")
	}
	var out struct {
		UserID json.Number `json:"user_id"`
		Role   string      `json:"role"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", "", err
	}
	return out.UserID.String(), out.Role, nil
}
