// membership-service: тарифы, абонементы и платежи. База данных: MySQL.
package main

import (
	"database/sql"
	"log"
	"net/http"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"fitness-club/internal/common"
)

var db *sql.DB

var schema = []string{
	`CREATE TABLE IF NOT EXISTS membership_plans (
		id INT AUTO_INCREMENT PRIMARY KEY,
		name VARCHAR(100) NOT NULL,
		price DECIMAL(10,2) NOT NULL,
		duration_days INT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS memberships (
		id INT AUTO_INCREMENT PRIMARY KEY,
		user_id BIGINT NOT NULL,
		plan_id INT NOT NULL,
		start_date DATE NOT NULL,
		end_date DATE NOT NULL,
		status VARCHAR(20) NOT NULL,
		INDEX idx_user (user_id),
		FOREIGN KEY (plan_id) REFERENCES membership_plans(id)
	)`,
	`CREATE TABLE IF NOT EXISTS payments (
		id INT AUTO_INCREMENT PRIMARY KEY,
		membership_id INT NOT NULL,
		amount DECIMAL(10,2) NOT NULL,
		paid_at DATETIME NOT NULL,
		FOREIGN KEY (membership_id) REFERENCES memberships(id)
	)`,
}

type Plan struct {
	ID           int     `json:"id"`
	Name         string  `json:"name"`
	Price        float64 `json:"price"`
	DurationDays int     `json:"duration_days"`
}

type Membership struct {
	ID        int       `json:"id"`
	UserID    int64     `json:"user_id"`
	PlanID    int       `json:"plan_id"`
	PlanName  string    `json:"plan_name,omitempty"`
	StartDate time.Time `json:"start_date"`
	EndDate   time.Time `json:"end_date"`
	Status    string    `json:"status"`
}

func main() {
	common.Retry("membership", func() error {
		var err error
		db, err = sql.Open("mysql", common.Env("MYSQL_DSN", "fitness:fitness@tcp(mysql:3306)/membership?parseTime=true&loc=UTC"))
		if err != nil {
			return err
		}
		return db.Ping()
	})
	for _, q := range schema {
		if _, err := db.Exec(q); err != nil {
			log.Fatalf("[membership] ошибка схемы: %v", err)
		}
	}
	seedPlans()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /plans", listPlans)
	mux.HandleFunc("POST /memberships", buy)
	mux.HandleFunc("GET /memberships/me", myMemberships)
	mux.HandleFunc("GET /memberships/active", active) // внутренний, для booking-service
	common.Run("membership", mux)
}

func seedPlans() {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM membership_plans`).Scan(&n); err != nil || n > 0 {
		return
	}
	db.Exec(`INSERT INTO membership_plans(name, price, duration_days) VALUES
		('Месяц', 2500.00, 30), ('3 месяца', 6500.00, 90), ('Год', 20000.00, 365)`)
}

func listPlans(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Query(`SELECT id, name, price, duration_days FROM membership_plans ORDER BY id`)
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	defer rows.Close()
	plans := []Plan{}
	for rows.Next() {
		var p Plan
		if rows.Scan(&p.ID, &p.Name, &p.Price, &p.DurationDays) == nil {
			plans = append(plans, p)
		}
	}
	common.JSON(w, http.StatusOK, plans)
}

// buy создаёт абонемент и платёж в одной транзакции (оплата условная).
func buy(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	var in struct {
		PlanID int `json:"plan_id"`
	}
	if !common.Decode(w, r, &in) {
		return
	}
	var plan Plan
	err := db.QueryRow(`SELECT id, name, price, duration_days FROM membership_plans WHERE id = ?`, in.PlanID).
		Scan(&plan.ID, &plan.Name, &plan.Price, &plan.DurationDays)
	if err == sql.ErrNoRows {
		common.Error(w, http.StatusNotFound, "тариф не найден")
		return
	} else if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}

	start := time.Now().UTC().Truncate(24 * time.Hour)
	end := start.AddDate(0, 0, plan.DurationDays)

	tx, err := db.Begin()
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO memberships(user_id, plan_id, start_date, end_date, status) VALUES(?,?,?,?, 'active')`,
		uid, plan.ID, start.Format("2006-01-02"), end.Format("2006-01-02"))
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	mid, _ := res.LastInsertId()
	if _, err = tx.Exec(`INSERT INTO payments(membership_id, amount, paid_at) VALUES(?,?,?)`, mid, plan.Price, time.Now().UTC()); err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	if err = tx.Commit(); err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	common.JSON(w, http.StatusCreated, Membership{
		ID: int(mid), UserID: uid, PlanID: plan.ID, PlanName: plan.Name,
		StartDate: start, EndDate: end, Status: "active",
	})
}

func myMemberships(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	rows, err := db.Query(`SELECT m.id, m.user_id, m.plan_id, p.name, m.start_date, m.end_date, m.status
		FROM memberships m JOIN membership_plans p ON p.id = m.plan_id
		WHERE m.user_id = ? ORDER BY m.end_date DESC`, uid)
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	defer rows.Close()
	list := []Membership{}
	for rows.Next() {
		var m Membership
		if rows.Scan(&m.ID, &m.UserID, &m.PlanID, &m.PlanName, &m.StartDate, &m.EndDate, &m.Status) == nil {
			list = append(list, m)
		}
	}
	common.JSON(w, http.StatusOK, list)
}

// active — внутренний эндпоинт: есть ли у пользователя действующий абонемент.
func active(w http.ResponseWriter, r *http.Request) {
	uid := r.URL.Query().Get("user_id")
	var end time.Time
	err := db.QueryRow(`SELECT end_date FROM memberships
		WHERE user_id = ? AND status = 'active' AND end_date >= CURDATE()
		ORDER BY end_date DESC LIMIT 1`, uid).Scan(&end)
	if err == sql.ErrNoRows {
		common.JSON(w, http.StatusOK, map[string]any{"active": false})
		return
	} else if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	common.JSON(w, http.StatusOK, map[string]any{"active": true, "end_date": end})
}
