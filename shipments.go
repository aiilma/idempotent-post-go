package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxBodyBytes = 4096
	// Дольше этого запрос не ждёт ни базу, ни другой запрос с тем же ключом.
	requestTimeout = 5 * time.Second
)

type order struct {
	PlantID  int64 `json:"plant_id"`
	Quantity int32 `json:"quantity"`
}

type receipt struct {
	ShipmentID  int64 `json:"shipment_id"`
	LeftInStock int32 `json:"left_in_stock"`
}

// refusal это отказ, который клиент увидит как есть. Остальные ошибки он видит как 500.
type refusal struct {
	status  int
	message string
}

func (r refusal) Error() string { return r.message }

func newHandler(db *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /shipments", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
		defer cancel()

		key, err := uuid.Parse(r.Header.Get("Idempotency-Key"))
		if err != nil {
			respondError(w, refusal{http.StatusBadRequest, "в заголовке Idempotency-Key нужен UUID без кавычек"})
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		if err != nil {
			respondError(w, refusal{http.StatusBadRequest, "тело запроса не прочитано или слишком большое"})
			return
		}
		var o order
		if err := json.Unmarshal(body, &o); err != nil || o.PlantID <= 0 || o.Quantity <= 0 {
			respondError(w, refusal{http.StatusBadRequest, "нужны plant_id и quantity больше нуля"})
			return
		}

		reply, err := ship(ctx, db, key, sha256.Sum256(body), o)
		if err != nil {
			respondError(w, err)
			return
		}
		respond(w, http.StatusCreated, reply)
	})
	return mux
}

// ship отгружает растения один раз на каждый ключ, сколько бы раз ни пришёл запрос.
func ship(ctx context.Context, db *pgxpool.Pool, key uuid.UUID, bodyHash [sha256.Size]byte, o order) ([]byte, error) {
	// Read Committed важен для savedReply: каждая команда видит всё, что закоммичено к её началу.
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) // после Commit ничего не делает

	// Занимаем ключ. Если запрос с тем же ключом ещё выполняется, база ждёт здесь, чем он кончится.
	claimed, err := tx.Exec(ctx,
		`INSERT INTO processed_requests (request_key, body_hash) VALUES ($1, $2) ON CONFLICT (request_key) DO NOTHING`,
		key, bodyHash[:])
	if err != nil {
		return nil, err
	}
	if claimed.RowsAffected() == 0 {
		return savedReply(ctx, tx, key, bodyHash)
	}

	var done receipt
	err = tx.QueryRow(ctx,
		`INSERT INTO shipments (plant_id, quantity) VALUES ($1, $2) RETURNING id`,
		o.PlantID, o.Quantity).Scan(&done.ShipmentID)
	if err != nil {
		return nil, explain(err)
	}
	err = tx.QueryRow(ctx,
		`UPDATE plants SET in_stock = in_stock - $2 WHERE id = $1 RETURNING in_stock`,
		o.PlantID, o.Quantity).Scan(&done.LeftInStock)
	if err != nil {
		return nil, explain(err)
	}

	reply, err := json.Marshal(done)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE processed_requests SET reply = $2 WHERE request_key = $1`, key, string(reply)); err != nil {
		return nil, err
	}
	return reply, tx.Commit(ctx)
}

// savedReply возвращает ответ на первый запрос с этим ключом, если тело было тем же.
func savedReply(ctx context.Context, tx pgx.Tx, key uuid.UUID, bodyHash [sha256.Size]byte) ([]byte, error) {
	var firstHash []byte
	var reply string
	err := tx.QueryRow(ctx,
		`SELECT body_hash, reply FROM processed_requests WHERE request_key = $1`, key).Scan(&firstHash, &reply)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(firstHash, bodyHash[:]) {
		return nil, refusal{http.StatusUnprocessableEntity, "этот ключ уже использован для другого запроса"}
	}
	return []byte(reply), nil
}

// explain переводит нарушенное ограничение базы в отказ, понятный клиенту.
func explain(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.ConstraintName {
		case "stock_not_negative":
			return refusal{http.StatusConflict, "на складе нет столько саженцев"}
		case "plant_exists":
			return refusal{http.StatusNotFound, "такого растения нет"}
		}
	}
	return err
}

func respondError(w http.ResponseWriter, err error) {
	var r refusal
	if !errors.As(err, &r) {
		log.Print(err)
		r = refusal{http.StatusInternalServerError, "что-то сломалось, повторите запрос с тем же ключом"}
	}
	body, _ := json.Marshal(map[string]string{"error": r.message})
	respond(w, r.status, body)
}

func respond(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(body, '\n'))
}
