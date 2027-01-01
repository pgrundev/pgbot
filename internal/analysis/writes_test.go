package analysis

import "testing"

func TestWritesTo(t *testing.T) {
	for text, want := range map[string]bool{
		"INSERT INTO orders (a) VALUES ($1)":                                          true,
		"insert into public.orders values ($1) on conflict (id) do update set a = $2": true,
		"UPDATE ONLY orders SET a = $1 WHERE id = $2":                                 true,
		`DELETE FROM "public"."orders" WHERE id = $1`:                                 true,
		"MERGE INTO orders o USING s ON o.id = s.id WHEN MATCHED THEN DELETE":         true,
		"WITH gone AS (DELETE FROM orders RETURNING *) SELECT count(*) FROM gone":     true,
		"COPY orders (id, a) FROM STDIN":                                              true,
		"COPY orders TO STDOUT":                                                       false,
		"SELECT * FROM orders WHERE id = $1 FOR UPDATE":                               false,
		"SELECT * FROM orders o FOR NO KEY UPDATE OF orders":                          false,
		"INSERT INTO audit SELECT * FROM orders":                                      false,
		"INSERT INTO audit VALUES ($1) ON CONFLICT (id) DO UPDATE SET orders = $2":    false,
		"UPDATE archive.orders SET a = $1":                                            false,
		"INSERT INTO orders_old VALUES ($1)":                                          false,
		"INSERT INTO orders VALUES ('":                                                false,
	} {
		if got := WritesTo(text, "public.orders"); got != want {
			t.Errorf("%s: %v", text, got)
		}
	}
	if WritesTo("INSERT INTO orders VALUES ($1)", "") {
		t.Error("no table")
	}
}

func TestNames(t *testing.T) {
	for text, want := range map[string]bool{
		"SELECT * FROM orders WHERE id = $1":                      true,
		"SELECT 1 FROM public.orders o":                           true,
		"SELECT 1 FROM customers c, orders o":                     true,
		"SELECT 1 FROM a JOIN \"orders\" ON true":                 true,
		"WITH x AS (SELECT 1 FROM orders) SELECT * FROM x":        true,
		"UPDATE ONLY orders SET a = $1":                           true,
		"DELETE FROM a USING orders WHERE a.id = orders.id":       true,
		"SELECT id, orders FROM customers":                        false,
		"SELECT 1 FROM archive.orders":                            false,
		"SELECT orders.id FROM customers AS c WHERE c.orders = 1": false,
		"SELECT 'open": false,
	} {
		if got := Names(text, "public.orders"); got != want {
			t.Errorf("%s: %v", text, got)
		}
	}
}
