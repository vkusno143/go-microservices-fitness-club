// booking-service: залы, занятия и запись клиентов. База данных: MongoDB.
// Для событий используется Redis Stream (брокер сообщений, не база данных сервиса).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"fitness-club/internal/common"
)

type Hall struct {
	ID       primitive.ObjectID `bson:"_id,omitempty" json:"id"`
	Name     string             `bson:"name" json:"name"`
	Capacity int                `bson:"capacity" json:"capacity"`
}

type Class struct {
	ID        primitive.ObjectID `bson:"_id,omitempty" json:"id"`
	HallID    primitive.ObjectID `bson:"hall_id" json:"hall_id"`
	TrainerID string             `bson:"trainer_id" json:"trainer_id"` // ID документа в trainer-service
	Title     string             `bson:"title" json:"title"`
	StartTime time.Time          `bson:"start_time" json:"start_time"`
	Capacity  int                `bson:"capacity" json:"capacity"`
}

type Booking struct {
	ID       primitive.ObjectID `bson:"_id,omitempty" json:"id"`
	ClassID  primitive.ObjectID `bson:"class_id" json:"class_id"`
	UserID   int64              `bson:"user_id" json:"user_id"` // ID пользователя из auth-service
	Status   string             `bson:"status" json:"status"`
	BookedAt time.Time          `bson:"booked_at" json:"booked_at"`
}

var (
	halls, classes, bookings *mongo.Collection
	rdb                      *redis.Client
	membershipURL            string
	httpClient               = &http.Client{Timeout: 5 * time.Second}
)

func main() {
	ctx := context.Background()
	membershipURL = common.Env("MEMBERSHIP_URL", "http://membership-service:8080")

	var client *mongo.Client
	common.Retry("booking", func() error {
		c, err := mongo.Connect(ctx, options.Client().ApplyURI(common.Env("MONGO_URI", "mongodb://mongo:27017")))
		if err != nil {
			return err
		}
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := c.Ping(pctx, nil); err != nil {
			return err
		}
		client = c
		return nil
	})
	d := client.Database("fitness")
	halls, classes, bookings = d.Collection("halls"), d.Collection("classes"), d.Collection("bookings")

	// Один клиент — одна запись на занятие.
	_, err := bookings.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "class_id", Value: 1}, {Key: "user_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	if err != nil {
		log.Fatalf("[booking] индекс: %v", err)
	}
	seedHalls(ctx)

	rdb = redis.NewClient(&redis.Options{Addr: common.Env("REDIS_ADDR", "redis:6379")})
	common.Retry("booking-redis", func() error { return rdb.Ping(ctx).Err() })

	mux := http.NewServeMux()
	mux.HandleFunc("GET /halls", listHalls)
	mux.HandleFunc("POST /classes", createClass)
	mux.HandleFunc("GET /classes", listClasses)
	mux.HandleFunc("POST /bookings", book)
	mux.HandleFunc("GET /bookings/me", myBookings)
	common.Run("booking", mux)
}

func seedHalls(ctx context.Context) {
	if n, err := halls.CountDocuments(ctx, bson.M{}); err != nil || n > 0 {
		return
	}
	halls.InsertMany(ctx, []any{
		Hall{Name: "Тренажёрный зал", Capacity: 40},
		Hall{Name: "Зал групповых программ", Capacity: 20},
		Hall{Name: "Бассейн", Capacity: 15},
	})
}

func listHalls(w http.ResponseWriter, r *http.Request) {
	cur, err := halls.Find(r.Context(), bson.M{})
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	out := []Hall{}
	if err := cur.All(r.Context(), &out); err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	common.JSON(w, http.StatusOK, out)
}

func createClass(w http.ResponseWriter, r *http.Request) {
	if !common.RequireAdmin(w, r) {
		return
	}
	var in Class
	if !common.Decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Title) == "" || in.TrainerID == "" || in.HallID.IsZero() || in.StartTime.IsZero() {
		common.Error(w, http.StatusBadRequest, "нужны title, trainer_id, hall_id и start_time (RFC3339)")
		return
	}
	var hall Hall
	if err := halls.FindOne(r.Context(), bson.M{"_id": in.HallID}).Decode(&hall); err != nil {
		common.Error(w, http.StatusBadRequest, "зал не найден")
		return
	}
	if in.Capacity <= 0 || in.Capacity > hall.Capacity {
		in.Capacity = hall.Capacity
	}
	in.ID = primitive.NilObjectID
	res, err := classes.InsertOne(r.Context(), in)
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	in.ID = res.InsertedID.(primitive.ObjectID)
	common.JSON(w, http.StatusCreated, in)
}

func listClasses(w http.ResponseWriter, r *http.Request) {
	cur, err := classes.Find(r.Context(), bson.M{}, options.Find().SetSort(bson.D{{Key: "start_time", Value: 1}}))
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	out := []Class{}
	if err := cur.All(r.Context(), &out); err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	common.JSON(w, http.StatusOK, out)
}

// hasActiveMembership спрашивает membership-service (межсервисный вызов по REST).
func hasActiveMembership(uid int64) (bool, error) {
	resp, err := httpClient.Get(fmt.Sprintf("%s/memberships/active?user_id=%s", membershipURL, url.QueryEscape(fmt.Sprint(uid))))
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("membership-service ответил %d", resp.StatusCode)
	}
	var out struct {
		Active bool `json:"active"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	return out.Active, nil
}

func book(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	var in struct {
		ClassID primitive.ObjectID `json:"class_id"`
	}
	if !common.Decode(w, r, &in) {
		return
	}
	if in.ClassID.IsZero() {
		common.Error(w, http.StatusBadRequest, "нужен class_id")
		return
	}
	ctx := r.Context()

	var cl Class
	if err := classes.FindOne(ctx, bson.M{"_id": in.ClassID}).Decode(&cl); err != nil {
		common.Error(w, http.StatusNotFound, "занятие не найдено")
		return
	}

	// Шаг: проверяем абонемент в другом сервисе.
	active, err := hasActiveMembership(uid)
	if err != nil {
		common.Error(w, http.StatusBadGateway, "membership-service недоступен: "+err.Error())
		return
	}
	if !active {
		common.Error(w, http.StatusPaymentRequired, "нет активного абонемента — сначала купите абонемент")
		return
	}

	taken, err := bookings.CountDocuments(ctx, bson.M{"class_id": cl.ID})
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	if int(taken) >= cl.Capacity {
		common.Error(w, http.StatusConflict, "мест нет")
		return
	}

	b := Booking{ClassID: cl.ID, UserID: uid, Status: "confirmed", BookedAt: time.Now().UTC()}
	res, err := bookings.InsertOne(ctx, b)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			common.Error(w, http.StatusConflict, "вы уже записаны на это занятие")
			return
		}
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	b.ID = res.InsertedID.(primitive.ObjectID)

	// Событие для notification-service.
	err = rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: common.StreamBookingEvents,
		Values: map[string]any{
			"type":       "booking_created",
			"user_id":    uid,
			"class_id":   cl.ID.Hex(),
			"title":      cl.Title,
			"start_time": cl.StartTime.UTC().Format(time.RFC3339),
		},
	}).Err()
	if err != nil {
		log.Printf("[booking] не удалось отправить событие: %v", err)
	}
	common.JSON(w, http.StatusCreated, b)
}

func myBookings(w http.ResponseWriter, r *http.Request) {
	uid, ok := common.RequireUser(w, r)
	if !ok {
		return
	}
	cur, err := bookings.Find(r.Context(), bson.M{"user_id": uid})
	if err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	out := []Booking{}
	if err := cur.All(r.Context(), &out); err != nil {
		common.Error(w, http.StatusInternalServerError, "ошибка БД")
		return
	}
	common.JSON(w, http.StatusOK, out)
}
