-- +goose Up
CREATE TABLE plants (
    id       bigint  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name     text    NOT NULL,
    in_stock integer NOT NULL CONSTRAINT stock_not_negative CHECK (in_stock >= 0)
);

CREATE TABLE shipments (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    plant_id   bigint      NOT NULL CONSTRAINT plant_exists REFERENCES plants (id),
    quantity   integer     NOT NULL CHECK (quantity > 0),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX shipments_plant_id ON shipments (plant_id);

CREATE TABLE processed_requests (
    request_key uuid        PRIMARY KEY,
    body_hash   bytea       NOT NULL,
    -- Пустой только внутри транзакции: ключ занимаем до отгрузки, ответ известен после неё.
    reply       text,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE processed_requests;
DROP TABLE shipments;
DROP TABLE plants;
