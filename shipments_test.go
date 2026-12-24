package main

import (
	"net/http"
	"testing"
	"uuid"
)

// Тесты ходят по HTTP в настоящий обработчик, а он пишет в настоящий PostgreSQL.
// Помощники лежат в nursery_test.go.

// Сервер всё записал, но ответ до клиента не дошёл. Клиент повторяет запрос с тем же ключом.
func TestLostReply(t *testing.T) {
	n := newNursery(t, 10, loseFirstReply)
	key := uuid.New().String()

	if _, err := n.post(key, n.order(5)); err == nil {
		t.Fatal("первый ответ должен был потеряться")
	}
	n.expect(1, 5)

	// Между попытками склад изменился: повтор должен вернуть тот самый потерянный ответ, а не новый остаток.
	n.mustPost(uuid.New().String(), n.order(2), http.StatusCreated)
	repeat := n.mustPost(key, n.order(5), http.StatusCreated)

	if repeat.LeftInStock != 5 {
		t.Errorf("в повторном ответе остаток %d, а в потерянном было 5", repeat.LeftInStock)
	}
	n.expect(2, 3)
}

// Два запроса с одним ключом пришли одновременно. Второй ждёт первого и получает его ответ.
func TestSimultaneousRequests(t *testing.T) {
	n := newNursery(t, 10)
	key, body := uuid.New().String(), n.order(5)

	// Чужая незаконченная транзакция держит растение, поэтому первый запрос остановится на полпути.
	other, err := n.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(t.Context())
	if _, err := other.Exec(t.Context(), `UPDATE plants SET in_stock = in_stock WHERE id = $1`, n.plant); err != nil {
		t.Fatal(err)
	}

	replies := make(chan reply, 2)
	send := func() {
		got, err := n.post(key, body)
		if err != nil {
			t.Error(err)
		}
		replies <- got
	}
	go send()
	n.waitUntilBlocked("UPDATE plants") // первый занял ключ, записал отгрузку и ждёт растение
	go send()
	n.waitUntilBlocked("INSERT INTO processed_requests") // второй ждёт, чем кончится первый
	if err := other.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	one, two := <-replies, <-replies
	if one.Status != http.StatusCreated || one != two {
		t.Errorf("ответы должны быть одинаковыми, получили %+v и %+v", one, two)
	}
	n.expect(1, 5)
}

// Ключ тот же, а количество в теле другое: старый ответ здесь был бы обманом.
func TestSameKeyOtherBody(t *testing.T) {
	n := newNursery(t, 20)
	key := uuid.New().String()

	n.mustPost(key, n.order(5), http.StatusCreated)
	n.mustPost(key, n.order(6), http.StatusUnprocessableEntity)
	n.expect(1, 15)
}

// Саженцев не хватило, когда ключ и отгрузка уже вставлены. Откат убирает всё, и ключ снова свободен.
func TestRollback(t *testing.T) {
	n := newNursery(t, 3)
	key, body := uuid.New().String(), n.order(5)

	n.mustPost(key, body, http.StatusConflict)
	n.expect(0, 3)

	if _, err := n.db.Exec(t.Context(), `UPDATE plants SET in_stock = 10 WHERE id = $1`, n.plant); err != nil {
		t.Fatal(err)
	}
	n.mustPost(key, body, http.StatusCreated)
	n.expect(1, 5)
}

// Граница защиты: одинаковые запросы с разными ключами это две разные отгрузки.
func TestOtherKeySameBody(t *testing.T) {
	n := newNursery(t, 10)

	n.mustPost(uuid.New().String(), n.order(5), http.StatusCreated)
	n.mustPost(uuid.New().String(), n.order(5), http.StatusCreated)
	n.expect(2, 0)
}

func TestBadRequests(t *testing.T) {
	n := newNursery(t, 10)
	key := uuid.New().String()

	for _, c := range []struct {
		name, key, body string
		status          int
	}{
		{"нет ключа", "", n.order(5), http.StatusBadRequest},
		{"ключ не UUID", "7F3A", n.order(5), http.StatusBadRequest},
		{"не JSON", key, "пять яблонь", http.StatusBadRequest},
		{"количество ноль", key, n.order(0), http.StatusBadRequest},
		{"нет такого растения", key, `{"plant_id": 999999999, "quantity": 5}`, http.StatusNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := n.post(c.key, c.body)
			if err != nil || got.Status != c.status {
				t.Errorf("код ответа %d, ошибка %v, ожидали %d", got.Status, err, c.status)
			}
		})
	}
	n.expect(0, 10)

	// Отказы не заняли ключ: правильный запрос с ним проходит.
	n.mustPost(key, n.order(5), http.StatusCreated)
	n.expect(1, 5)
}
