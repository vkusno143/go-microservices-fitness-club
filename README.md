# Фитнес-клуб: 6 микросервисов на Go

Приложение и сервер на Go. Шесть микросервисов, у каждого **своя база данных, и все базы разного типа**
(не таблицы одной СУБД). Вход в систему — один API Gateway.

| Сервис | Отвечает за | БД |
|---|---|---|
| `services/auth` | регистрация, вход, JWT, роли | **PostgreSQL** |
| `services/membership` | тарифы, абонементы, платежи | **MySQL** |
| `services/booking` | залы, занятия, запись клиентов | **MongoDB** |
| `services/trainer` | тренеры, специализации, отзывы, поиск | **Elasticsearch** |
| `services/progress` | замеры тела, журнал тренировок | **InfluxDB** |
| `services/notification` | уведомления | **Redis** |
| `gateway` | единая точка входа, проверка токена | — |
| `client` | консольное приложение-клиент (демо) | — |


## Архитектура

```
client ── HTTP ──▶ ┌──────────────────────────┐   (порт 8080)
                   │       api-gateway        │
                   │   проверка JWT + прокси  │
                   └────────────┬─────────────┘
                                │ добавляет X-User-ID, X-User-Role
   ┌────────────┬────────────┬──┴─────────┬────────────┬────────────┐
   ▼            ▼            ▼            ▼            ▼            ▼
 auth      membership     booking     trainer      progress   notification
   │            │            │            │            │            │
   ▼            ▼            ▼            ▼            ▼            ▼
PostgreSQL    MySQL       MongoDB   Elasticsearch  InfluxDB       Redis

booking ──REST──▶ membership   (есть ли активный абонемент?)
booking ──Redis Stream "booking_events"──▶ notification
```

## Запуск

Нужен только Docker.

```bash
docker compose up --build          # поднимает 6 БД, 6 сервисов и шлюз (порт 8080)
docker compose --profile demo run --rm client   # прогон полного сценария
```

Первый запуск занимает несколько минут: Elasticsearch стартует дольше остальных,
сервисы сами ждут свои базы (повторяют подключение до ~2 минут).

Без Docker (нужны запущенные БД): `go mod tidy`, затем `go run ./services/auth` и т. д.
Адреса баз и сервисов задаются переменными окружения (см. `docker-compose.yml`).

## Как всё работает

1. Клиент → **gateway** (`/api/<сервис>/<путь>`, REST/JSON, заголовок `Authorization: Bearer <JWT>`).
2. Gateway спрашивает **auth-service** (`GET /validate`), кто пришёл, и передаёт запрос сервису
   с заголовками `X-User-ID` и `X-User-Role`. Внешние заголовки с такими именами отбрасываются.
3. Запись на занятие: **booking** → REST-вызов **membership** («есть ли активный абонемент?») →
   запись в MongoDB → событие в **Redis Stream** `booking_events` → **notification** читает его и
   сохраняет уведомление в Redis.

Регистрация с email `admin@fitness.local` (переменная `ADMIN_EMAIL`) даёт роль `admin`.
Только админ может создавать занятия и тренеров.

## API (через gateway)

| Метод и путь | Описание |
|---|---|
| `POST /api/auth/register`, `POST /api/auth/login` | регистрация и вход (без токена) |
| `GET /api/auth/me` | профиль |
| `GET /api/membership/plans` | тарифы |
| `POST /api/membership/memberships` `{"plan_id":1}` | купить абонемент |
| `GET /api/membership/memberships/me` | мои абонементы |
| `GET /api/booking/halls` | залы |
| `POST /api/booking/classes` (admin) | создать занятие |
| `GET /api/booking/classes` | расписание |
| `POST /api/booking/bookings` `{"class_id":"..."}` | записаться |
| `GET /api/booking/bookings/me` | мои записи |
| `POST /api/trainer/trainers` (admin), `GET /api/trainer/trainers?q=йога`, `GET /api/trainer/trainers/{id}` | тренеры, поиск, карточка со средним рейтингом |
| `POST /api/trainer/reviews`, `GET /api/trainer/reviews?trainer_id=` | отзывы |
| `POST /api/progress/measurements`, `GET /api/progress/measurements/me` | замеры тела |
| `POST /api/progress/workouts`, `GET /api/progress/workouts/me` | тренировки |
| `GET /api/notification/notifications/me` | уведомления |

## Связь с ER-диаграммой

- Связи **внутри** одной БД реализованы так, как подходит этой БД: внешние ключи в PostgreSQL и MySQL,
  ссылки на `_id` в MongoDB.
- Связь «тренер — специализации» (M:N) в Elasticsearch хранится массивом внутри документа тренера,
  а справочник упражнений в InfluxDB — тегом `exercise`. Так принято в этих СУБД.
- Связи **между** сервисами (`user_id`, `trainer_id`) — это просто сохранённые ID, без внешних ключей.

## Упрощения (для учебного проекта)

- Оплата условная: платёж записывается сразу.
- Проверка мест на занятии не защищена от гонок при одновременных записях.
- Пароли хешируются bcrypt, но секрет JWT и пароли БД в `docker-compose.yml` — демонстрационные.

## Материалы проекта

- `docs/fitness-club-flow.drawio` — схема микросервисов (открывается на https://app.diagrams.net/).
- `docs/` — презентация проекта (файл `go_microservices_5min.pptx` или `.pdf`).
