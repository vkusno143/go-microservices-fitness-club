// progress-service: замеры тела и журнал тренировок. База данных: InfluxDB (временные ряды).
// Работаем с InfluxDB 2.x через HTTP API (запись — line protocol, чтение — Flux).
package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"fitness-club/internal/common"
)

var (
	influxURL, token, org, bucket string
	hc                            = &http.Client{Timeout: 10 * time.Second}
)

func main() {
	influxURL = strings.TrimRight(common.Env("INFLUX_URL", "http://influxdb:8086"), "/")
	token = common.Env("INFLUX_TOKEN", "fitness-token")
	org = common.Env("INFLUX_ORG", "fitness")
	bucket = common.Env("INFLUX_BUCKET", "progress")

	common.Retry("progress", func() error {
		resp, err := hc.Get(influxURL + "/health")
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("influxdb ответил %d", resp.StatusCode)
		}
		return nil
	})

	mux := http.NewServeMux()
	mux.HandleFunc("POST /measurements", addMeasurement)
	mux.HandleFunc("GET /measurements/me", myMeasurements)
	mux.HandleFunc("POST /workouts", addWorkout)
	mux.HandleFunc("GET /workouts/me", myWorkouts)
	common.Run("progress", mux)
}

// ---------- Работа с InfluxDB ----------

func write(line string) error {
	u := fmt.Sprintf("%s/api/v2/write?org=%s&bucket=%s&precision=s", influxURL, url.QueryEscape(org), url.QueryEscape(bucket))
	req, _ := http.NewRequest("POST", u, strings.NewReader(line))
	req.Header.Set("Authorization", "Token "+token)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("influxdb ответил %d: %s", resp.StatusCode, b)
	}
	return nil
}

// flux выполняет запрос и возвращает строки как список map[колонка]значение.
func flux(q string) ([]map[string]string, error) {
	body, _ := json.Marshal(map[string]any{
		"query":   q,
		"type":    "flux",
		"dialect": map[string]any{"annotations": []string{}, "header": true, "delimiter": ","},
	})
	req, _ := http.NewRequest("POST", fmt.Sprintf("%s/api/v2/query?org=%s", influxURL, url.QueryEscape(org)), bytes.NewReader(body))
	req.Header.Set("Authorization", "Token "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/csv")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("influxdb ответил %d: %s", resp.StatusCode, b)
	}
	rd := csv.NewReader(resp.Body)
	rd.FieldsPerRecord = -1
	var (
		header []string
		rows   []map[string]string
	)
	for {
		rec, err := rd.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(rec) <= 1 { // пустая строка разделяет таблицы
			header = nil
			continue
		}
		if header == nil {
			header = rec
			continue
		}
		row := map[string]string{}
		for i, h := range header {
			if i < len(rec) {
				row[h] = rec[i]
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func tag(s string) string {
	return strings.NewReplacer(" ", `\ `, ",", `\,`, "=", `\=`).Replace(s)
}

func f(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func num(row map[string]string, k string) *float64 {
	s, ok := row[k]
	if !ok || s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &v
}

func history(measurement string, uid int64, limit int) ([]map[string]string, error) {
	q := fmt.Sprintf(`from(bucket: %q)
	  |> range(start: -3650d)
	  |> filter(fn: (r) => r._measurement == %q and r.user_id == "%d")
	  |> pivot(rowKey: ["_time"], columnKey: ["_field"], valueColumn: "_value")`, bucket, measurement, uid)
	rows, err := flux(q)
	if err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["_time"] > rows[j]["_time"] })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

// ---------- Обработчики ----------

func addMeasurement(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	var in struct {
		Weight  float64  `json:"weight"`
		BodyFat *float64 `json:"body_fat"`
		Height  *float64 `json:"height"`
	}
	if !common.Decode(w, r, &in) {
		return
	}
	if in.Weight <= 0 {
		common.Error(w, http.StatusBadRequest, "нужен weight (кг)")
		return
	}
	fields := []string{"weight=" + f(in.Weight)}
	if in.BodyFat != nil {
		fields = append(fields, "body_fat="+f(*in.BodyFat))
	}
	if in.Height != nil {
		fields = append(fields, "height="+f(*in.Height))
	}
	line := fmt.Sprintf("measurement,user_id=%d %s %d", uid, strings.Join(fields, ","), time.Now().Unix())
	if err := write(line); err != nil {
		common.Error(w, http.StatusBadGateway, err.Error())
		return
	}
	common.JSON(w, http.StatusCreated, map[string]any{"status": "saved"})
}

func myMeasurements(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	rows, err := history("measurement", uid, 100)
	if err != nil {
		common.Error(w, http.StatusBadGateway, err.Error())
		return
	}
	type point struct {
		Time    string   `json:"time"`
		Weight  *float64 `json:"weight,omitempty"`
		BodyFat *float64 `json:"body_fat,omitempty"`
		Height  *float64 `json:"height,omitempty"`
	}
	out := []point{}
	for _, row := range rows {
		out = append(out, point{row["_time"], num(row, "weight"), num(row, "body_fat"), num(row, "height")})
	}
	common.JSON(w, http.StatusOK, out)
}

func addWorkout(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	var in struct {
		Exercise string  `json:"exercise"`
		Sets     int     `json:"sets"`
		Reps     int     `json:"reps"`
		Weight   float64 `json:"weight"`
	}
	if !common.Decode(w, r, &in) {
		return
	}
	in.Exercise = strings.TrimSpace(in.Exercise)
	if in.Exercise == "" || in.Sets <= 0 || in.Reps <= 0 {
		common.Error(w, http.StatusBadRequest, "нужны exercise, sets и reps")
		return
	}
	// Справочник упражнений (Exercise из ER-диаграммы) в InfluxDB хранится как тег exercise.
	line := fmt.Sprintf("workout,user_id=%d,exercise=%s sets=%di,reps=%di,weight=%s %d",
		uid, tag(in.Exercise), in.Sets, in.Reps, f(in.Weight), time.Now().Unix())
	if err := write(line); err != nil {
		common.Error(w, http.StatusBadGateway, err.Error())
		return
	}
	common.JSON(w, http.StatusCreated, map[string]any{"status": "saved"})
}

func myWorkouts(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	rows, err := history("workout", uid, 100)
	if err != nil {
		common.Error(w, http.StatusBadGateway, err.Error())
		return
	}
	type entry struct {
		Time     string   `json:"time"`
		Exercise string   `json:"exercise"`
		Sets     *float64 `json:"sets,omitempty"`
		Reps     *float64 `json:"reps,omitempty"`
		Weight   *float64 `json:"weight,omitempty"`
	}
	out := []entry{}
	for _, row := range rows {
		out = append(out, entry{row["_time"], row["exercise"], num(row, "sets"), num(row, "reps"), num(row, "weight")})
	}
	common.JSON(w, http.StatusOK, out)
}
