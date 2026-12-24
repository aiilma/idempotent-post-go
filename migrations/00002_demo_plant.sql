-- Растение с id 1 для примера с curl из README. Тесты заводят себе свои.

-- +goose Up
INSERT INTO plants (name, in_stock) VALUES ('Яблоня', 100);

-- +goose Down
DELETE FROM plants WHERE name = 'Яблоня';
