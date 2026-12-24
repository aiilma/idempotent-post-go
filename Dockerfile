FROM golang:1.27.5-alpine
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Сервер и тесты собираются вместе с образом, поэтому сам запуск занимает секунды.
RUN --mount=type=cache,target=/root/.cache/go-build \
    go vet ./... && go build -o /bin/server . && go test -c -o /bin/tests .
CMD ["/bin/server"]
