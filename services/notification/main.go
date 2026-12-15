// notification-service: читает события из Redis Stream и хранит уведомления.
// База данных: Redis.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"fitness-club/internal/common"
)

const (
	group    = "notifications"
	consumer = "notification-1"
)

var rdb *redis.Client

type Notification struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

func main() {
	ctx := context.Background()
	rdb = redis.NewClient(&redis.Options{Addr: common.Env("REDIS_ADDR", "redis:6379")})
	common.Retry("notification", func() error { return rdb.Ping(ctx).Err() })

	err := rdb.XGroupCreateMkStream(ctx, common.StreamBookingEvents, group, "0").Err()
	if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
		log.Fatalf("[notification] группа потребителей: %v", err)
	}
	go consume(ctx)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /notifications/me", myNotifications)
	common.Run("notification", mux)
}

func consume(ctx context.Context) {
	for {
		res, err := rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group:    group,
			Consumer: consumer,
			Streams:  []string{common.StreamBookingEvents, ">"},
			Count:    10,
			Block:    5 * time.Second,
		}).Result()
		if err == redis.Nil {
			continue
		}
		if err != nil {
			log.Printf("[notification] чтение потока: %v", err)
			time.Sleep(2 * time.Second)
			continue
		}
		for _, s := range res {
			for _, m := range s.Messages {
				handle(ctx, m)
				rdb.XAck(ctx, common.StreamBookingEvents, group, m.ID)
			}
		}
	}
}

func str(v map[string]any, k string) string {
	s, _ := v[k].(string)
	return s
}

func handle(ctx context.Context, m redis.XMessage) {
	uid := str(m.Values, "user_id")
	if uid == "" {
		return
	}
	n := Notification{ID: m.ID, Type: str(m.Values, "type"), CreatedAt: time.Now().UTC()}
	switch n.Type {
	case "booking_created":
		start := str(m.Values, "start_time")
		if t, err := time.Parse(time.RFC3339, start); err == nil {
			start = t.Format("02.01.2006 15:04") + " UTC"
		}
		n.Text = fmt.Sprintf("Вы записаны на занятие «%s», начало: %s", str(m.Values, "title"), start)
	default:
		n.Text = "Новое событие"
	}
	b, _ := json.Marshal(n)
	key := "notifications:" + uid
	pipe := rdb.Pipeline()
	pipe.LPush(ctx, key, b)
	pipe.LTrim(ctx, key, 0, 99)
	if _, err := pipe.Exec(ctx); err != nil {
		log.Printf("[notification] сохранение: %v", err)
		return
	}
	log.Printf("[notification] пользователю %s: %s", uid, n.Text)
}

func myNotifications(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	items, err := rdb.LRange(r.Context(), fmt.Sprintf("notifications:%d", uid), 0, 49).Result()
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка Redis")
		return
	}
	out := make([]json.RawMessage, 0, len(items))
	for _, it := range items {
		out = append(out, json.RawMessage(it))
	}
	common.JSON(w, http.StatusOK, out)
}
