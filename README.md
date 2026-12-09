# PlanLens

**只看，不改。** 一个把 SQL 执行计划画成树、把「估算 vs 实际」摊开、再自动告诉你哪里不对的桌面工具。

支持 **MySQL / PostgreSQL / SQLite**，Windows 桌面端（Wails v2 + React + Go），本地运行，不连云端。

![PlanLens 主界面](docs/screenshots/overview.png)

> 截图里是一条 `LIMIT 20 OFFSET 100000` 的深分页：Index Scan 估 62.3 万行、真的读了 10.0 万行，最终只返回 20 行。诊断卡把这笔账直接算给你看。

---

## 为什么做这个

`EXPLAIN` 的原始输出有两个坑：

1. **它是一段文本或 JSON，不是结构**。要看出"这棵树的钱花在哪"，得自己在几百行缩进里数。
2. **估算行数会骗人**。优化器猜 20 行、真跑 10 万行的事每天都在发生，而 `EXPLAIN` 只给你猜的那个数。

PlanLens 做两件事：把计划归一化成统一树，然后**打开「实测行数」让语句真跑一次**，拿到每个节点的真实行数与真实耗时，跟估算并排比。剩下的判断交给内置的 11 条诊断规则。

---

## 能做什么

| | |
| --- | --- |
| **统一计划树** | 三种数据库的计划归一化成同一棵树：节点类型、估算/实际行数、自身耗时、成本占比、扫描顺序 |
| **估算 vs 实际** | 对数刻度双条对照，一眼看出低估 100 倍还是高估 30000 倍 |
| **自动诊断** | 11 条规则，每条都给「为什么 / 证据 / 怎么改」，能落地的直接给可复制 SQL |
| **对象浏览器** | 库 → 表 → 列/索引/DDL，点表名自动填 `SELECT ... LIMIT 100` 模板 |
| **指定数据库** | 下拉切换当前库/模式，之后 SQL 里不必再写 `库名.表名` |
| **只读防线** | 词法校验只放行 `SELECT`/`WITH` + 会话只读 + 连接池固定单连接 |

---

## 三个数据库，都真跑过

| | MySQL 8.0.18+ | MySQL 5.7 / 5.6 / MariaDB | PostgreSQL | SQLite |
| --- | --- | --- | --- | --- |
| 计划来源 | `EXPLAIN ANALYZE`（TREE） | `EXPLAIN FORMAT=JSON` + `SELECT COUNT(*)` 包一层 | `EXPLAIN (ANALYZE, FORMAT JSON)` | `EXPLAIN QUERY PLAN` + 真跑数结果集 |
| 逐节点真实行数 | ✅ | ❌ 只有整条语句的真实行数 | ✅ | ❌ 同左 |
| 实测模式开关 | ✅ | 自动降级（服务器回 1064 才换方案） | ✅ | 只给总行数 |
| 成本列 | 自身独占成本 | 估算成本 | 自身独占成本 | — |
| 验证环境 | 8.0.44 真机 | 伪 5.7.17-log + 1064 识别单测 | 17.5 真机 | `seeddemo` 生成的 demo.db |

MySQL 5.7 的处理不是"报错就完"：先发 `EXPLAIN ANALYZE`，只有服务器回 `1064 / 1065 / 1235`（不认识这个语法）才降级；超时与权限错（1142）不降级，避免把"没权限"误判成"版本不支持"。降级后横幅会写明当前能做到哪一步。

![MySQL 5.7 自动降级](docs/screenshots/mysql57-fallback.png)

## 估算 vs 实际：让计划自己交代

不开实测时看到的是优化器的猜测；打开右上角「实测行数」后，语句会被真实执行一次（**只读会话 + 只放行 SELECT，写不进去**），每个节点换成真实行数与自身耗时。

![估算 vs 实际对比](docs/screenshots/analyze-vs-estimate.png)

双条是对数刻度的：左边灰条是估算，右边彩条是实际，红色 `低估 64×` 这类标签直接挂在节点上，不用自己算。

---

## 自动诊断：11 条规则

诊断卡回答三件事——有没有问题、为什么、怎么改。每条结论都带证据，证据里的数字全部取自**你这条查询自己的计划**，不是模板话术。

| 规则 | 触发条件 | 输出 |
| --- | --- | --- |
| 冗余 JOIN | 某张表的列在 SELECT / WHERE / GROUP BY / ORDER BY 里一次都没出现 | 建议删掉，并给孤儿行验证 SQL |
| 大表全表扫 | 顺序扫描 ≥ 5 万行，过滤后只剩 < 35% | 建议索引：等值列在前、范围列在后 |
| 并行伪偏差 | 实际 ≈ 估算 ×（worker 数 + 1） | 提示别去做 ANALYZE，那是并行造成的 |
| 排序落盘 | `Sort Method` 含 `external merge` | 调 `work_mem`，或减少参与排序的数据 |
| 真实估算偏差 | 实际/估算 ≥ 10 或 ≤ 0.1（顶层是 `LIMIT` 的高估不报） | ANALYZE、调统计目标、加扩展统计 |
| 嵌套循环放大 | Nested Loop 内层循环 ≥ 200 次 | 检查内层连接列索引，或让它改走 Hash Join |
| 小结果集噪声 | 最终 ≤ 500 行但排序/聚合占比高 | 提示那些百分比是按成本算的，别优化 |
| 整条语句偏差 | 数据库只给整条语句的真实行数，且偏差 ≥ 10× | 报整条语句的偏差，说明逐节点要 8.0.18+ |
| **读放大（深分页）** | 带 `LIMIT/OFFSET`、顶层无聚合，某扫描节点实读 ≥ 1 万行且读/返 ≥ 100 | 「为了 N 行结果，读了 M 行」，给 keyset 分页模板 |
| **连接乘积** | 两张以上子表 JOIN 到同一主表的同一个键 | 「中间结果按乘积放大」，附计划里的真实倍数 |
| **最耗时节点兜底** | 各节点自身耗时合计 ≥ 300ms，最大者占 ≥ 30% 且没有别的结论指向它 | 「时间主要花在 X」；有反连接时改报「花了 N ms 只为确认一行都没有」 |

后三条是在真实 OMS 三表（订单 / 订单行 / 订单商品，100 万 / 150 万 / 300 万行）上跑十轮测试 SQL 时暴露的漏报，专门补的：

![读放大](docs/screenshots/rule-read-amplification.png)

![连接乘积](docs/screenshots/rule-join-product.png)

![反连接](docs/screenshots/rule-anti-join.png)

> 连接乘积那张里的 SQL，`sum(p.order_amount)` 实际被放大 4.5 倍（1.5 × 3）：`count(DISTINCT)` 能救计数，救不了求和。

诊断面板支持日间/夜间两套主题，也可以「⤢ 弹窗查看」：左边 SQL 原文、右边完整结论，两栏各自滚动对照。

![夜间模式诊断](docs/screenshots/diagnosis-dark.png)

---

## 对象浏览器

左侧树是 库/模式 → 表 → 列/索引/DDL。点表名自动生成一条 `SELECT ... LIMIT 100`；搜索结果同样能展开看表结构；右键可以复制表名或整段 `CREATE TABLE`。

![对象浏览器](docs/screenshots/object-browser.png)

![右键菜单](docs/screenshots/context-menu.png)

PostgreSQL 的视图走 `pg_get_viewdef`，MySQL 的视图从 `SHOW CREATE TABLE` 里取 `Create View` 列——视图的 DDL 不会退化成一句假的 `CREATE TABLE`。

## 指定数据库

连上之后顶部多一个下拉：MySQL 切库用带库名的 DSN 重连，PostgreSQL 只改 `search_path`（每条 SQL 前重钉一次，防连接重建后静默失效），SQLite 没有这个概念会明确返回不支持。切完就不用再在 SQL 里写 `库名.表名`。

![指定数据库](docs/screenshots/use-database.png)

---

## 快速开始

**直接下载**：Releases 里的 `PlanLens.exe`，双击运行，无需安装。

**从源码构建**（需要 Go 1.26+、Node 20+、[Wails CLI](https://wails.io/docs/gettingstarted/installation)）：

```bash
git clone https://github.com/<your-name>/planlens.git
cd planlens
wails build          # 产物在 build/bin/
```

开发模式用 `wails dev`，前端热更新。

**想先跑起来看效果**？不需要真库，一条命令生成演示库（6 万订单的 SQLite 小库，带用户/商品/订单/事件四张表和三个索引）：

```bash
go run ./cmd/seeddemo -out ./demo.db
```

```
演示库已生成: ./demo.db
  users     5000 行
  products  800 行
  orders    60000 行
  events    30000 行
  文件大小  9.4 MB
```

然后在界面里选 SQLite、填 `./demo.db` 即可。数据量是刻意调到能出真问题的：全表扫描、缺索引、深分页、连接放大都能在计划里现形。

运行测试：

```bash
go test ./internal/...    # 单测，不需要数据库
go vet ./...
```

连真库的端到端用例靠环境变量开启，没设置就自动跳过：

```bash
# PowerShell
$env:PLANLENS_PG_LIVE    = "pg://127.0.0.1:5432/planlens_om"
$env:PLANLENS_MYSQL_LIVE = "127.0.0.1:3306/planlens_om"
$env:PLANLENS_MYSQL_USER = "root"
$env:PLANLENS_MYSQL_PASS = ""
go test ./internal/store -run "TestMySQL|TestPG|Namespace" -v
```

## 命令行：plancheck

不想开界面，也可以直接在终端里拿计划 + 诊断：

```bash
# PostgreSQL
go run ./cmd/plancheck "pg://postgres@127.0.0.1:5432/planlens_om" \
  "SELECT * FROM om_order WHERE state='S' ORDER BY order_date DESC LIMIT 20 OFFSET 100000" -a

# MySQL
go run ./cmd/plancheck "mysql://root:@127.0.0.1:3307/planlens_om" \
  "SELECT count(*) FROM om_order o LEFT JOIN om_order_line l ON l.order_id=o.order_id WHERE l.order_id IS NULL" -a

# SQLite（给本地文件路径）
go run ./cmd/plancheck "./demo.db" "SELECT * FROM events LIMIT 10"
```

`-a` 表示带实测（ANALYZE）。加 `PLANCHECK_JSON=<path>` 可以把 `{result, advice, sql, report}` 整包导出，方便做回归对比。

---

## 只读是怎么保证的

一个会执行 SQL 的工具，最怕手滑。所以设了三层，任何一层单独成立都够用：

1. **语句层（词法）**：`internal/guard` 只放行 `SELECT` / `WITH`，拦多语句、写关键字、危险函数调用；界面上那排绿勾就是它的自检结果。
2. **会话层**：MySQL 建连后 `SET SESSION TRANSACTION READ ONLY`，PostgreSQL `SET default_transaction_read_only = on`，SQLite 用 `mode=ro` 打开文件。
3. **结构层**：普通模式只发 `EXPLAIN`，从不发用户的原始语句；只有显式打开「实测行数」才改发 `EXPLAIN ANALYZE`，而这时前两层已经把语句限死、会话也已只读。

连接池刻意固定成 1 条连接——只读设置是会话级的，多连接会绕过它。慢查询另有 60 秒超时兜底。

## 项目结构

```
sql-plan-viewer/
├── main.go                  Wails 入口
├── app.go                   暴露给前端的 App 方法（连接 / 元数据 / 分析 / 切库 / 复制）
├── cmd/plancheck/           命令行版：连库 → 取计划 → 诊断，端到端验证用
├── cmd/seeddemo/            生成演示库（seed.sql 用递归 CTE 造 6 万订单，无需外部 CLI）
├── internal/
│   ├── guard/               只读词法校验
│   ├── store/               连接与元数据（mysqlcompat.go 管版本降级，namespace.go 管切库）
│   ├── plan/                三种数据库的计划解析与归一化（postgres.go / mysql.go / sqlite.go）
│   └── advise/              诊断引擎（advise.go 基础规则，rules_extra.go 读放大 / 连接乘积 / 最耗时节点）
├── frontend/src/
│   ├── components/          PlanTree / AdvicePanel / ConnectionPanel / SchemaTree
│   └── ...
├── build/                   Wails 图标与打包资源
└── docs/screenshots/        README 用图
```

## 已知限制

- **SQLite 没有 `EXPLAIN ANALYZE`**：只能给估算计划 + 整条查询的真实返回行数，所以依赖真实行数/耗时的规则（读放大、最耗时节点）在 SQLite 上不会触发。宁可不报，也不猜。
- **MySQL 5.7 降级后只有总行数**：逐节点真实行数是 8.0.18 才有的能力，降级模式只保留连接乘积这类能靠 SQL 结构判断的规则。
- **只支持单条 `SELECT` / `WITH`**：多语句、`INSERT`、DDL 一律拒绝。这是特性，不是缺陷。
- **Windows 上验证最充分**：macOS/Linux 理论上 `wails build` 能出包（`build/darwin` 资源已就位），但没有实测。
- **演示库不进仓库**：`demo.db` 约 9MB，用 `go run ./cmd/seeddemo -out ./demo.db` 现场生成，脚本在 `cmd/seeddemo/seed.sql`，行数、状态分布、索引都写在里面，可改。

## 相关文档

- [使用说明](docs/使用说明.md)：逐功能说明、三库能力表、诊断规则细节
- [OMS 测试 SQL](docs/OMS测试SQL.sql)：十轮真实场景 SQL（深分页、冗余 JOIN、缺索引、反连接……）与改前/改后实测对照
