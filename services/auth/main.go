// auth-service: регистрация, вход, JWT и роли. База данных: PostgreSQL.
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"

	"fitness-club/internal/common"
)

var (
	db         *sql.DB
	jwtSecret  []byte
	adminEmail string
)

const schema = `
CREATE TABLE IF NOT EXISTS roles (
	id   SERIAL PRIMARY KEY,
	name TEXT UNIQUE NOT NULL
);
CREATE TABLE IF NOT EXISTS users (
	id            SERIAL PRIMARY KEY,
	email         TEXT UNIQUE NOT NULL,
	password_hash TEXT NOT NULL,
	full_name     TEXT NOT NULL,
	created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS user_roles (
	user_id INT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	role_id INT NOT NULL REFERENCES roles(id),
	PRIMARY KEY (user_id, role_id)
);
INSERT INTO roles(name) VALUES ('client'), ('trainer'), ('admin') ON CONFLICT DO NOTHING;
`

func main() {
	jwtSecret = []byte(common.Env("JWT_SECRET", "dev-secret-change-me"))
	adminEmail = strings.ToLower(common.Env("ADMIN_EMAIL", "admin@fitness.local"))

	common.Retry("auth", func() error {
		var err error
		db, err = sql.Open("postgres", common.Env("POSTGRES_DSN", "postgres://fitness:fitness@postgres:5432/auth?sslmode=disable"))
		if err != nil {
			return err
		}
		return db.Ping()
	})
	if _, err := db.Exec(schema); err != nil {
		log.Fatalf("[auth] не удалось создать таблицы: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /register", register)
	mux.HandleFunc("POST /login", login)
	mux.HandleFunc("GET /validate", validate)
	mux.HandleFunc("GET /me", me)
	common.Run("auth", mux)
}

// ---------- JWT (HS256) ----------

type claims struct {
	Sub  int64  `json:"sub"`
	Role string `json:"role"`
	Exp  int64  `json:"exp"`
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func sign(data string) string {
	m := hmac.New(sha256.New, jwtSecret)
	m.Write([]byte(data))
	return b64(m.Sum(nil))
}

func makeToken(uid int64, role string) string {
	header := b64([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, _ := json.Marshal(claims{Sub: uid, Role: role, Exp: time.Now().Add(24 * time.Hour).Unix()})
	data := header + "." + b64(payload)
	return data + "." + sign(data)
}

func parseToken(tok string) (*claims, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil, errors.New("неверный формат токена")
	}
	if !hmac.Equal([]byte(sign(parts[0]+"."+parts[1])), []byte(parts[2])) {
		return nil, errors.New("неверная подпись")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	var c claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if c.Exp < time.Now().Unix() {
		return nil, errors.New("токен истёк")
	}
	return &c, nil
}

// ---------- Обработчики ----------

func register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		FullName string `json:"full_name"`
	}
	if !common.Decode(w, r, &in) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if !strings.Contains(email, "@") || len(in.Password) < 6 || strings.TrimSpace(in.FullName) == "" {
		common.Error(w, http.StatusBadRequest, "нужны email, full_name и пароль от 6 символов")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка хеширования")
		return
	}
	role := "client"
	if email == adminEmail {
		role = "admin"
	}

	tx, err := db.Begin()
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	defer tx.Rollback()

	var id int64
	err = tx.QueryRow(`INSERT INTO users(email, password_hash, full_name) VALUES($1,$2,$3) RETURNING id`,
		email, string(hash), strings.TrimSpace(in.FullName)).Scan(&id)
	if err != nil {
		var pe *pq.Error
		if errors.As(err, &pe) && pe.Code == "23505" {
			common.Error(w, http.StatusConflict, "пользователь с таким email уже существует")
			return
		}
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	if _, err = tx.Exec(`INSERT INTO user_roles(user_id, role_id) SELECT $1, id FROM roles WHERE name = $2`, id, role); err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	if err = tx.Commit(); err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	common.JSON(w, http.StatusCreated, map[string]any{"id": id, "email": email, "role": role})
}

func login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !common.Decode(w, r, &in) {
		return
	}
	var (
		id   int64
		hash string
		role string
	)
	err := db.QueryRow(`
		SELECT u.id, u.password_hash,
		       COALESCE((SELECT r.name FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		                 WHERE ur.user_id = u.id ORDER BY r.id DESC LIMIT 1), 'client')
		FROM users u WHERE u.email = $1`, strings.ToLower(strings.TrimSpace(in.Email))).Scan(&id, &hash, &role)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(in.Password)) != nil {
		common.Error(w, http.StatusUnauthorized, "неверный email или пароль")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"token": makeToken(id, role), "role": role})
}

// validate вызывается шлюзом: проверяет токен и возвращает id и роль пользователя.
func validate(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	c, err := parseToken(tok)
	if err != nil {
		common.Error(w, http.StatusUnauthorized, err.Error())
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"user_id": c.Sub, "role": c.Role})
}

func me(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	var email, name string
	if err := db.QueryRow(`SELECT email, full_name FROM users WHERE id = $1`, uid).Scan(&email, &name); err != nil {
		common.Error(w, http.StatusNotFound, "пользователь не найден")
		return
	}
	rows, err := db.Query(`SELECT r.name FROM user_roles ur JOIN roles r ON r.id = ur.role_id WHERE ur.user_id = $1`, uid)
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	defer rows.Close()
	roles := []string{}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			roles = append(roles, n)
		}
	}
	common.JSON(w, http.StatusOK, map[string]any{"id": uid, "email": email, "full_name": name, "roles": roles})
}
