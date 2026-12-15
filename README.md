# Фитнес-клуб: 6 микросервисов на Go

Учебный backend для фитнес-клуба: абонементы, запись на занятия, тренеры, замеры и тренировки, уведомления.
Приложение и сервер на Go. Шесть микросервисов, у каждого **своя база данных, и все базы разного типа**
(не таблицы одной СУБД). Вход в систему — один API Gateway.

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

- Клиент общается только со шлюзом. Шлюз спрашивает auth-service (`GET /validate`), кто пришёл,
  и передаёт запрос сервису с заголовками `X-User-ID` и `X-User-Role`. Внешние заголовки с такими именами отбрасываются.
- Каждый сервис работает только со своей базой данных. Данные других сервисов доступны только через их API.
- Снаружи — REST/JSON с JWT. Между сервисами — REST. События — Redis Stream.

## Сервисы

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

Роли: `client` (обычный пользователь), `trainer`, `admin`. Регистрация с email `admin@fitness.local`
(переменная `ADMIN_EMAIL`) даёт роль `admin`. Только админ может создавать занятия и тренеров.

## Сценарий: запись на занятие

1. Клиент → **gateway**: `POST /api/booking/bookings` с заголовком `Authorization: Bearer <JWT>`.
2. Gateway проверяет токен в **auth-service**.
3. Gateway передаёт запрос в **booking-service**.
4. booking спрашивает **membership-service**: есть ли у клиента активный абонемент.
5. Если да, запись сохраняется в **MongoDB** (уникальный индекс не даёт записаться дважды).
6. booking публикует событие `booking_created` в **Redis Stream** `booking_events`.
7. **notification-service** читает событие и сохраняет уведомление в Redis.
8. Gateway возвращает клиенту ответ «запись подтверждена».

## Запуск

Нужен только Docker.

```bash
docker compose up --build          # поднимает 6 БД, 6 сервисов и шлюз (порт 8080)
docker compose --profile demo run --rm client   # прогон полного сценария
```

После запуска откройте в браузере **http://localhost:8080**: там простая веб-страница (вход, занятия, абонементы, записи, тренеры, уведомления). Чтобы создавать занятия и тренеров, зарегистрируйтесь с email `admin@fitness.local`.

Первый запуск занимает несколько минут: Elasticsearch стартует дольше остальных,
сервисы сами ждут свои базы (повторяют подключение до ~2 минут).

Без Docker (нужны запущенные БД): `go mod tidy`, затем `go run ./services/auth` и т. д.
Адреса баз и сервисов задаются переменными окружения (см. ниже и `docker-compose.yml`).

## Проверка вручную (curl)

```bash
# регистрация и вход
curl -s -X POST localhost:8080/api/auth/register -d '{"email":"ivan@test.ru","password":"secret123","full_name":"Иван Петров"}'
TOKEN=$(curl -s -X POST localhost:8080/api/auth/login -d '{"email":"ivan@test.ru","password":"secret123"}' | sed 's/.*"token":"\([^"]*\)".*/\1/')

# тарифы и покупка абонемента
curl -s localhost:8080/api/membership/plans -H "Authorization: Bearer $TOKEN"
curl -s -X POST localhost:8080/api/membership/memberships -H "Authorization: Bearer $TOKEN" -d '{"plan_id":1}'

# расписание и уведомления
curl -s localhost:8080/api/booking/classes -H "Authorization: Bearer $TOKEN"
curl -s localhost:8080/api/notification/notifications/me -H "Authorization: Bearer $TOKEN"
```

Полный прогон со всеми шагами делает демо-клиент (`client`).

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

## Переменные окружения

| Переменная | Сервис | По умолчанию |
|---|---|---|
| `PORT` | все | `8080` |
| `POSTGRES_DSN` | auth | `postgres://fitness:fitness@postgres:5432/auth?sslmode=disable` |
| `JWT_SECRET` | auth | `dev-secret-change-me` |
| `ADMIN_EMAIL` | auth | `admin@fitness.local` |
| `MYSQL_DSN` | membership | `fitness:fitness@tcp(mysql:3306)/membership?parseTime=true&loc=UTC` |
| `MONGO_URI` | booking | `mongodb://mongo:27017` |
| `REDIS_ADDR` | booking, notification | `redis:6379` |
| `MEMBERSHIP_URL` | booking, gateway | `http://membership-service:8080` |
| `ELASTIC_URL` | trainer | `http://elasticsearch:9200` |
| `INFLUX_URL`, `INFLUX_TOKEN`, `INFLUX_ORG`, `INFLUX_BUCKET` | progress | `http://influxdb:8086`, `fitness-token`, `fitness`, `progress` |
| `AUTH_URL`, `BOOKING_URL`, `TRAINER_URL`, `PROGRESS_URL`, `NOTIFICATION_URL` | gateway | `http://<сервис>-service:8080` |
| `GATEWAY_URL` | client | `http://gateway:8080` |

## Структура проекта

```
.
├── gateway/                 # API Gateway: проверка JWT, проксирование
│   └── web/index.html       # простой фронтенд (одна страница, отдаётся шлюзом)
├── services/
│   ├── auth/                # PostgreSQL
│   ├── membership/          # MySQL
│   ├── booking/             # MongoDB + Redis Stream (публикация событий)
│   ├── trainer/             # Elasticsearch
│   ├── progress/            # InfluxDB
│   └── notification/        # Redis (чтение событий и хранение уведомлений)
├── client/                  # консольный демо-клиент
├── internal/common/         # общие функции: JSON, ошибки, переменные окружения
├── docs/                    # схема diagrams.net и презентация
├── docker-compose.yml
├── Dockerfile               # один Dockerfile для всех сервисов (ARG TARGET)
└── go.mod
```

## События (Redis Stream `booking_events`)

| Тип события | Публикует | Читает | Поля |
|---|---|---|---|
| `booking_created` | booking | notification | `user_id`, `class_id`, `title`, `start_time` |

## Связь с ER-диаграммой

- Связи **внутри** одной БД реализованы так, как подходит этой БД: внешние ключи в PostgreSQL и MySQL,
  ссылки на `_id` в MongoDB.
- Связь «тренер — специализации» (M:N) в Elasticsearch хранится массивом внутри документа тренера,
  а справочник упражнений в InfluxDB — тегом `exercise`. Так принято в этих СУБД.
- Связи **между** сервисами (`user_id`, `trainer_id`) — это просто сохранённые ID, без внешних ключей.

## Материалы проекта

- `docs/fitness-club-flow.drawio` — схема микросервисов (открывается на https://app.diagrams.net/).
- `docs/presentation.pdf` — презентация проекта.

## Упрощения (для учебного проекта)

- Оплата условная: платёж записывается сразу.
- Проверка мест на занятии не защищена от гонок при одновременных записях.
- Пароли хешируются bcrypt, но секрет JWT и пароли БД в `docker-compose.yml` — демонстрационные.
