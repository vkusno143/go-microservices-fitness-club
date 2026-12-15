# Один Dockerfile для всех сервисов: TARGET выбирает, что собирать.
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY . .
RUN go mod tidy
ARG TARGET
RUN CGO_ENABLED=0 go build -o /out/app ${TARGET}

FROM alpine:3.20
COPY --from=build /out/app /app
CMD ["/app"]
