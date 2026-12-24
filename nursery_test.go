package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// loseFirstReply даёт обработчику закончить работу, выбрасывает первый ответ и рвёт соединение.
func loseFirstReply(next http.Handler) http.Handler {
	var lost atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if lost.CompareAndSwap(false, true) {
			next.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		next.ServeHTTP(w, r)
	})
}

// nursery это питомник одного теста: сервер и одно растение, которого другие тесты не трогают.
type nursery struct {
	t      *testing.T
	db     *pgxpool.Pool
	server *httptest.Server
	plant  int64
}

func newNursery(t *testing.T, inStock int, wrap ...func(http.Handler) http.Handler) *nursery {
	t.Helper()
	db, err := openDB(t.Context(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	handler := newHandler(db)
	for _, w := range wrap {
		handler = w(handler)
	}
	n := &nursery{t: t, db: db, server: httptest.NewServer(handler)}
	t.Cleanup(n.server.Close)

	err = db.QueryRow(t.Context(),
		`INSERT INTO plants (name, in_stock) VALUES ($1, $2) RETURNING id`, t.Name(), inStock).Scan(&n.plant)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (n *nursery) order(quantity int) string {
	return fmt.Sprintf(`{"plant_id": %d, "quantity": %d}`, n.plant, quantity)
}

type reply struct {
	Status int
	receipt
}

func (n *nursery) post(key, body string) (reply, error) {
	return n.postContext(n.t.Context(), key, body)
}

func (n *nursery) postContext(ctx context.Context, key, body string) (got reply, err error) {
	request, err := http.NewRequestWithContext(ctx, "POST", n.server.URL+"/shipments", strings.NewReader(body))
	if err != nil {
		return got, err
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := n.server.Client().Do(request)
	if err != nil {
		return got, err
	}
	defer response.Body.Close()
	got.Status = response.StatusCode
	err = json.NewDecoder(response.Body).Decode(&got.receipt)
	return got, err
}

func (n *nursery) mustPost(key, body string, status int) reply {
	n.t.Helper()
	got, err := n.post(key, body)
	if err != nil {
		n.t.Fatal(err)
	}
	if got.Status != status {
		n.t.Fatalf("код ответа %d, ожидали %d", got.Status, status)
	}
	return got
}

// expect сверяет, что записано в базе: сколько отгрузок и сколько саженцев осталось.
func (n *nursery) expect(shipments, inStock int) {
	n.t.Helper()
	var gotShipments, gotInStock int
	err := n.db.QueryRow(n.t.Context(),
		`SELECT (SELECT count(*) FROM shipments WHERE plant_id = plants.id), in_stock FROM plants WHERE id = $1`,
		n.plant).Scan(&gotShipments, &gotInStock)
	if err != nil {
		n.t.Fatal(err)
	}
	if gotShipments != shipments || gotInStock != inStock {
		n.t.Errorf("в базе отгрузок %d и остаток %d, ожидали %d и %d", gotShipments, gotInStock, shipments, inStock)
	}
}

// holdPlant занимает растение чужой незаконченной транзакцией. Его отгрузки останавливаются на полпути, пока не вызвать release.
func (n *nursery) holdPlant() (release func()) {
	n.t.Helper()
	other, err := n.db.Begin(n.t.Context())
	if err != nil {
		n.t.Fatal(err)
	}
	release = func() { other.Rollback(context.Background()) }
	n.t.Cleanup(release)
	if _, err := other.Exec(n.t.Context(), `UPDATE plants SET in_stock = in_stock WHERE id = $1`, n.plant); err != nil {
		n.t.Fatal(err)
	}
	return release
}

// waitQueued ждёт, пока запрос к базе с таким началом не встанет в очередь за чужой транзакцией
// или, если queued равно false, пока он из неё не выйдет.
func (n *nursery) waitQueued(queryStart string, queued bool) {
	n.t.Helper()
	for range 300 {
		var found bool
		err := n.db.QueryRow(n.t.Context(),
			`SELECT EXISTS (SELECT FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock' AND starts_with(query, $1))`,
			queryStart).Scan(&found)
		if err != nil {
			n.t.Fatal(err)
		}
		if found == queued {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	n.t.Fatalf("запрос %q: не дождались, чтобы в очереди было %t", queryStart, queued)
}
