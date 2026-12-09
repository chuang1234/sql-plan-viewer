-- PlanLens 演示库（SQLite）
--
-- 一张小型的电商单库：用户 / 商品 / 订单 / 事件。
-- 数据量刻意做到"能出真问题"：orders 6 万行、events 3 万行、users 5 千、products 8 百，
-- 足够让全表扫描、缺索引、深分页、连接放大这些问题真的出现在计划里。
--
-- 生成方式（不需要装 sqlite3）：
--   go run ./cmd/seeddemo -out ./demo.db
--
-- 也可以直接用 sqlite3 CLI 灌：
--   sqlite3 demo.db < cmd/seeddemo/seed.sql

PRAGMA journal_mode = OFF;
PRAGMA synchronous = OFF;

BEGIN;

DROP VIEW IF EXISTS v_order_summary;
DROP TABLE IF EXISTS events;
DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS products;
DROP TABLE IF EXISTS users;

CREATE TABLE users (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL,
  city       TEXT,
  created_at TEXT
);

CREATE TABLE products (
  id    INTEGER PRIMARY KEY,
  sku   TEXT,
  title TEXT,
  price REAL
);

CREATE TABLE orders (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL,
  product_id INTEGER,
  amount     REAL NOT NULL,
  status     TEXT,
  created_at TEXT
);

CREATE TABLE events (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER,
  event_type TEXT,
  payload    TEXT,
  created_at TEXT
);

-- users：5000 行，城市按 8 个均匀分布，注册时间从 2023-06-01 起每 3 分钟一个
INSERT INTO users (id, name, city, created_at)
WITH RECURSIVE seq(n) AS (
  SELECT 1
  UNION ALL
  SELECT n + 1 FROM seq WHERE n < 5000
)
SELECT
  n,
  '用户' || printf('%04d', n),
  CASE abs(random()) % 8
    WHEN 0 THEN '上海' WHEN 1 THEN '北京' WHEN 2 THEN '深圳' WHEN 3 THEN '杭州'
    WHEN 4 THEN '南京' WHEN 5 THEN '成都' WHEN 6 THEN '广州' ELSE '武汉'
  END,
  datetime('2023-06-01 00:00:00', '+' || (n * 3) || ' minutes')
FROM seq;

-- products：800 行，价格 19.9 起每件加 5
INSERT INTO products (id, sku, title, price)
WITH RECURSIVE seq(n) AS (
  SELECT 1
  UNION ALL
  SELECT n + 1 FROM seq WHERE n < 800
)
SELECT
  n,
  'SKU-' || printf('%04d', n),
  '商品 ' || printf('%04d', n),
  round(19.9 + n * 5.0, 2)
FROM seq;

-- orders：6 万行，2024-01-01 起每 7 分钟一单，状态大致按 60/20/15/5 分布
INSERT INTO orders (id, user_id, product_id, amount, status, created_at)
WITH RECURSIVE seq(n) AS (
  SELECT 1
  UNION ALL
  SELECT n + 1 FROM seq WHERE n < 60000
)
SELECT
  n,
  1 + abs(random()) % 5000,
  1 + abs(random()) % 800,
  round(10.0 + abs(random()) % 4990 + (abs(random()) % 100) / 100.0, 2),
  CASE
    WHEN abs(random()) % 100 < 60 THEN 'paid'
    WHEN abs(random()) % 100 < 80 THEN 'pending'
    WHEN abs(random()) % 100 < 95 THEN 'canceled'
    ELSE 'refunded'
  END,
  datetime('2024-01-01 00:00:00', '+' || (n * 7) || ' minutes')
FROM seq;

-- events：3 万行，行为日志，用户随机落在 1..5000
INSERT INTO events (id, user_id, event_type, payload, created_at)
WITH RECURSIVE seq(n) AS (
  SELECT 1
  UNION ALL
  SELECT n + 1 FROM seq WHERE n < 30000
)
SELECT
  n,
  1 + abs(random()) % 5000,
  CASE abs(random()) % 5
    WHEN 0 THEN 'login' WHEN 1 THEN 'view' WHEN 2 THEN 'cart'
    WHEN 3 THEN 'pay' ELSE 'logout'
  END,
  '{"page":"' || CASE abs(random()) % 4
    WHEN 0 THEN '/home' WHEN 1 THEN '/list' WHEN 2 THEN '/detail' ELSE '/checkout'
  END || '"}',
  datetime('2024-01-01 00:00:00', '+' || (n * 13) || ' minutes')
FROM seq;

CREATE INDEX idx_users_city        ON users(city);
CREATE INDEX idx_orders_user       ON orders(user_id);
CREATE INDEX idx_orders_status     ON orders(status);
CREATE INDEX idx_orders_created    ON orders(created_at);
CREATE INDEX idx_orders_product    ON orders(product_id);
CREATE INDEX idx_events_user       ON events(user_id);
CREATE INDEX idx_events_created    ON events(created_at);

-- 一个视图，用来演示对象浏览器里的视图 DDL（不是 CREATE TABLE 假动作）
CREATE VIEW v_order_summary AS
SELECT u.city,
       count(*)        AS orders,
       round(sum(o.amount), 2) AS amount
FROM orders o
JOIN users u ON u.id = o.user_id
GROUP BY u.city;

COMMIT;

ANALYZE;