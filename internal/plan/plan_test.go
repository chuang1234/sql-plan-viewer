package plan

import (
	"encoding/json"
	"testing"
)

const mysqlSample = `{
  "query_block": {
    "select_id": 1,
    "cost_info": { "query_cost": "120.50" },
    "ordering_operation": {
      "using_filesort": true,
      "nested_loop": [
        {
          "table": {
            "table_name": "orders",
            "access_type": "ALL",
            "possible_keys": ["idx_user"],
            "rows_examined_per_scan": 5000,
            "rows_produced_per_join": 500,
            "filtered": "10.00",
            "cost_info": {
              "read_cost": "80.00",
              "eval_cost": "20.00",
              "prefix_cost": "100.00"
            },
            "attached_condition": "(orders.status = 'PAID')"
          }
        },
        {
          "table": {
            "table_name": "users",
            "access_type": "eq_ref",
            "key": "PRIMARY",
            "rows_examined_per_scan": 1,
            "rows_produced_per_join": 500,
            "filtered": "100.00",
            "cost_info": {
              "read_cost": "10.00",
              "eval_cost": "5.00",
              "prefix_cost": "120.50"
            }
          }
        }
      ]
    }
  }
}`

func TestFromMySQL(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(mysqlSample), &doc); err != nil {
		t.Fatal(err)
	}
	res, err := FromMySQL(doc)
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalCost != 120.5 {
		t.Errorf("总成本解析错误: %v", res.TotalCost)
	}
	if res.Root == nil || len(res.Root.Children) != 1 {
		t.Fatalf("查询块下应有一个排序节点")
	}
	sortNode := res.Root.Children[0]
	if sortNode.Kind != "sort" {
		t.Errorf("排序节点类型错误: %s", sortNode.Kind)
	}
	if len(sortNode.Flags) == 0 || sortNode.Flags[0] != "文件排序" {
		t.Errorf("未识别出文件排序: %v", sortNode.Flags)
	}
	if len(sortNode.Children) != 2 {
		t.Fatalf("应有两个表节点，实际 %d", len(sortNode.Children))
	}

	orders := sortNode.Children[0]
	if orders.Title != "orders" {
		t.Errorf("表名解析错误: %s", orders.Title)
	}
	if orders.Kind != "scan" {
		t.Errorf("全表扫描类型错误: %s", orders.Kind)
	}
	if orders.Cost != 100 {
		t.Errorf("独占成本应为 80+20=100，实际 %v", orders.Cost)
	}
	found := false
	for _, f := range orders.Flags {
		if f == "全表扫描" {
			found = true
		}
	}
	if !found {
		t.Errorf("未标记全表扫描: %v", orders.Flags)
	}

	users := sortNode.Children[1]
	if users.Cost != 15 {
		t.Errorf("users 独占成本应为 15，实际 %v", users.Cost)
	}

	// 成本占比之和应接近 1
	var sum float64
	var walk func(n *Node)
	walk = func(n *Node) {
		sum += n.CostShare
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(res.Root)
	if sum < 0.95 || sum > 1.05 {
		t.Errorf("成本占比之和异常: %.3f", sum)
	}
}

const pgSample = `[
  {
    "Plan": {
      "Node Type": "Hash Join",
      "Join Type": "Inner",
      "Startup Cost": 1.10,
      "Total Cost": 230.50,
      "Plan Rows": 500,
      "Plan Width": 64,
      "Plans": [
        {
          "Node Type": "Seq Scan",
          "Relation Name": "orders",
          "Alias": "o",
          "Startup Cost": 0.00,
          "Total Cost": 150.00,
          "Plan Rows": 5000,
          "Plan Width": 32,
          "Filter": "(status = 'PAID'::text)"
        },
        {
          "Node Type": "Hash",
          "Startup Cost": 1.00,
          "Total Cost": 80.50,
          "Plan Rows": 500,
          "Plan Width": 32,
          "Plans": [
            {
              "Node Type": "Seq Scan",
              "Relation Name": "users",
              "Startup Cost": 0.00,
              "Total Cost": 80.00,
              "Plan Rows": 500,
              "Plan Width": 32
            }
          ]
        }
      ]
    }
  }
]`

func TestFromPostgres(t *testing.T) {
	var doc []any
	if err := json.Unmarshal([]byte(pgSample), &doc); err != nil {
		t.Fatal(err)
	}
	res, err := FromPostgres(doc)
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalCost != 230.5 {
		t.Errorf("总成本解析错误: %v", res.TotalCost)
	}
	root := res.Root
	if root.Title != "Hash Join" {
		t.Errorf("根节点错误: %s", root.Title)
	}
	if len(root.Children) != 2 {
		t.Fatalf("应有两个子节点")
	}

	seq := root.Children[0]
	if seq.Kind != "scan" {
		t.Errorf("Seq Scan 类型错误: %s", seq.Kind)
	}
	if seq.Sub != "orders (o)" {
		t.Errorf("表名/别名解析错误: %s", seq.Sub)
	}
	if seq.Cost != 150 {
		t.Errorf("Seq Scan 独占成本应为 150，实际 %v", seq.Cost)
	}

	hash := root.Children[1]
	if hash.Cost != 0.5 {
		t.Errorf("Hash 独占成本应为 0.5，实际 %v", hash.Cost)
	}
	if len(hash.Children) != 1 {
		t.Errorf("Hash 下应有一个子节点")
	}
}

func TestFromSQLite(t *testing.T) {
	rows := []SQLiteRow{
		{ID: 2, Parent: 0, Detail: "SCAN orders"},
		{ID: 3, Parent: 2, Detail: "USE TEMP B-TREE FOR ORDER BY"},
		{ID: 4, Parent: 0, Detail: "SEARCH users USING INDEX idx_id (id=?)"},
	}
	res := FromSQLite(rows)
	if len(res.Root.Children) != 2 {
		t.Fatalf("顶层节点应为 2 个，实际 %d", len(res.Root.Children))
	}
	if res.Root.Children[0].Title != "orders" {
		t.Errorf("表名解析错误: %s", res.Root.Children[0].Title)
	}
	if len(res.Root.Children[0].Children) != 1 {
		t.Errorf("SCAN 下应挂一个排序节点")
	}
	if res.Root.Children[1].Kind != "index" {
		t.Errorf("SEARCH 应识别为索引查找")
	}
}
