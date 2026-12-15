// trainer-service: тренеры, специализации и отзывы. База данных: Elasticsearch.
// Работаем с Elasticsearch через его REST API (net/http), без сторонних библиотек.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fitness-club/internal/common"
)

var (
	esURL string
	hc    = &http.Client{Timeout: 10 * time.Second}
)

// Trainer хранится одним документом. Связь «тренер — специализации» (M:N в ER-диаграмме)
// в Elasticsearch хранится как массив строк внутри документа.
type Trainer struct {
	ID              string   `json:"id,omitempty"`
	FullName        string   `json:"full_name"`
	Bio             string   `json:"bio"`
	ExperienceYears int      `json:"experience_years"`
	Specializations []string `json:"specializations"`
	RatingAvg       *float64 `json:"rating_avg,omitempty"`
	ReviewsCount    *int     `json:"reviews_count,omitempty"`
}

type Review struct {
	ID        string    `json:"id,omitempty"`
	TrainerID string    `json:"trainer_id"`
	UserID    int64     `json:"user_id"`
	Rating    int       `json:"rating"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type searchResp struct {
	Hits struct {
		Total struct {
			Value int `json:"value"`
		} `json:"total"`
		Hits []struct {
			ID     string          `json:"_id"`
			Source json.RawMessage `json:"_source"`
		} `json:"hits"`
	} `json:"hits"`
	Aggs struct {
		Avg struct {
			Value *float64 `json:"value"`
		} `json:"avg"`
	} `json:"aggregations"`
}

func esDo(method, path string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, esURL+path, rd)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil && err != io.EOF {
		return resp.StatusCode, err
	}
	return resp.StatusCode, nil
}

func ensureIndex(name string, mapping map[string]any) error {
	code, err := esDo("PUT", "/"+name, map[string]any{"mappings": mapping}, nil)
	if err != nil {
		return err
	}
	if code == 200 || code == 400 { // 400 — индекс уже существует
		return nil
	}
	return fmt.Errorf("elasticsearch ответил %d", code)
}

func main() {
	esURL = strings.TrimRight(common.Env("ELASTIC_URL", "http://elasticsearch:9200"), "/")
	common.Retry("trainer", func() error {
		code, err := esDo("GET", "/_cluster/health?wait_for_status=yellow&timeout=2s", nil, nil)
		if err != nil {
			return err
		}
		if code != 200 {
			return fmt.Errorf("кластер не готов (%d)", code)
		}
		return nil
	})
	err1 := ensureIndex("trainers", map[string]any{"properties": map[string]any{
		"full_name":        map[string]any{"type": "text"},
		"bio":              map[string]any{"type": "text"},
		"specializations":  map[string]any{"type": "text"},
		"experience_years": map[string]any{"type": "integer"},
	}})
	err2 := ensureIndex("reviews", map[string]any{"properties": map[string]any{
		"trainer_id": map[string]any{"type": "keyword"},
		"user_id":    map[string]any{"type": "long"},
		"rating":     map[string]any{"type": "integer"},
		"text":       map[string]any{"type": "text"},
		"created_at": map[string]any{"type": "date"},
	}})
	if err1 != nil || err2 != nil {
		log.Fatalf("[trainer] индексы: %v %v", err1, err2)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /trainers", createTrainer)
	mux.HandleFunc("GET /trainers", searchTrainers)
	mux.HandleFunc("GET /trainers/{id}", getTrainer)
	mux.HandleFunc("POST /reviews", createReview)
	mux.HandleFunc("GET /reviews", listReviews)
	common.Run("trainer", mux)
}

func createTrainer(w http.ResponseWriter, r *http.Request) {
	if !common.RequireAdmin(w, r) {
		return
	}
	var in Trainer
	if !common.Decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.FullName) == "" {
		common.Error(w, http.StatusBadRequest, "нужно full_name")
		return
	}
	if in.Specializations == nil {
		in.Specializations = []string{}
	}
	in.ID, in.RatingAvg, in.ReviewsCount = "", nil, nil
	var res struct {
		ID string `json:"_id"`
	}
	code, err := esDo("POST", "/trainers/_doc?refresh=wait_for", in, &res)
	if err != nil || code >= 300 {
		common.Error(w, http.StatusBadGateway, "elasticsearch недоступен")
		return
	}
	in.ID = res.ID
	common.JSON(w, http.StatusCreated, in)
}

func searchTrainers(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	query := map[string]any{"match_all": map[string]any{}}
	if q != "" {
		query = map[string]any{"multi_match": map[string]any{
			"query":     q,
			"fields":    []string{"full_name^2", "bio", "specializations"},
			"fuzziness": "AUTO",
		}}
	}
	var res searchResp
	code, err := esDo("POST", "/trainers/_search", map[string]any{"query": query, "size": 50}, &res)
	if err != nil || code != 200 {
		common.Error(w, http.StatusBadGateway, "elasticsearch недоступен")
		return
	}
	out := []Trainer{}
	for _, h := range res.Hits.Hits {
		var t Trainer
		if json.Unmarshal(h.Source, &t) == nil {
			t.ID = h.ID
			out = append(out, t)
		}
	}
	common.JSON(w, http.StatusOK, out)
}

func getTrainer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var doc struct {
		Found  bool    `json:"found"`
		Source Trainer `json:"_source"`
	}
	code, err := esDo("GET", "/trainers/_doc/"+url.PathEscape(id), nil, &doc)
	if err != nil {
		common.Error(w, http.StatusBadGateway, "elasticsearch недоступен")
		return
	}
	if code == 404 || !doc.Found {
		common.Error(w, http.StatusNotFound, "тренер не найден")
		return
	}
	t := doc.Source
	t.ID = id

	// Средняя оценка считается агрегацией Elasticsearch.
	var agg searchResp
	_, err = esDo("POST", "/reviews/_search", map[string]any{
		"size":             0,
		"track_total_hits": true,
		"query":            map[string]any{"term": map[string]any{"trainer_id": id}},
		"aggs":             map[string]any{"avg": map[string]any{"avg": map[string]any{"field": "rating"}}},
	}, &agg)
	if err == nil {
		cnt := agg.Hits.Total.Value
		t.ReviewsCount = &cnt
		t.RatingAvg = agg.Aggs.Avg.Value
	}
	common.JSON(w, http.StatusOK, t)
}

func createReview(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	var in Review
	if !common.Decode(w, r, &in) {
		return
	}
	if in.TrainerID == "" || in.Rating < 1 || in.Rating > 5 {
		common.Error(w, http.StatusBadRequest, "нужны trainer_id и rating от 1 до 5")
		return
	}
	var doc struct {
		Found bool `json:"found"`
	}
	code, err := esDo("GET", "/trainers/_doc/"+url.PathEscape(in.TrainerID)+"?_source=false", nil, &doc)
	if err != nil {
		common.Error(w, http.StatusBadGateway, "elasticsearch недоступен")
		return
	}
	if code == 404 || !doc.Found {
		common.Error(w, http.StatusNotFound, "тренер не найден")
		return
	}
	in.ID, in.UserID, in.CreatedAt = "", uid, time.Now().UTC()
	var res struct {
		ID string `json:"_id"`
	}
	code, err = esDo("POST", "/reviews/_doc?refresh=wait_for", in, &res)
	if err != nil || code >= 300 {
		common.Error(w, http.StatusBadGateway, "elasticsearch недоступен")
		return
	}
	in.ID = res.ID
	common.JSON(w, http.StatusCreated, in)
}

func listReviews(w http.ResponseWriter, r *http.Request) {
	tid := r.URL.Query().Get("trainer_id")
	if tid == "" {
		common.Error(w, http.StatusBadRequest, "нужен trainer_id")
		return
	}
	var res searchResp
	code, err := esDo("POST", "/reviews/_search", map[string]any{
		"query": map[string]any{"term": map[string]any{"trainer_id": tid}},
		"sort":  []any{map[string]any{"created_at": "desc"}},
		"size":  50,
	}, &res)
	if err != nil || code != 200 {
		common.Error(w, http.StatusBadGateway, "elasticsearch недоступен")
		return
	}
	out := []Review{}
	for _, h := range res.Hits.Hits {
		var rv Review
		if json.Unmarshal(h.Source, &rv) == nil {
			rv.ID = h.ID
			out = append(out, rv)
		}
	}
	common.JSON(w, http.StatusOK, out)
}
