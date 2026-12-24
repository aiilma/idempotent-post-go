// Склад питомника: сервер с одной операцией, которую безопасно повторять.
package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

func main() {
	db, err := openDB(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}

	server := http.Server{
		Addr:    ":8080",
		Handler: newHandler(db),
		// Клиент, который не дослал запрос, не держит соединение вечно.
		ReadTimeout: 2 * requestTimeout,
	}
	log.Print("сервер слушает порт 8080")
	log.Fatal(server.ListenAndServe())
}

// openDB подключается к базе и применяет миграции, которых в ней ещё нет.
func openDB(ctx context.Context, url string) (*pgxpool.Pool, error) {
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("подключение к базе: %w", err)
	}
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("миграции: %w", err)
	}
	return db, nil
}

func migrate(ctx context.Context, db *pgxpool.Pool) error {
	files, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return err
	}
	conn := stdlib.OpenDBFromPool(db)
	defer conn.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, conn, files)
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}
