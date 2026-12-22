package render

import (
	"fmt"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestHeadlineAndObjectNames(t *testing.T) {
	var many []string
	for i := range 13 {
		many = append(many, fmt.Sprintf("t%d", i))
	}
	for _, c := range []struct {
		f            model.Finding
		title, names string
	}{
		{model.Finding{Title: "2 foreign key(s) bad", Objects: []string{"a", "b"}}, "2 foreign key(s) bad", "a, b"},
		{model.Finding{Title: "2 foreign key(s) bad", Objects: []string{"a", "a"}}, "2 foreign key(s) bad", "a"},
		{model.Finding{Title: "2 foreign key(s) bad", Objects: []string{"a", "b"}, NewObjects: []string{"b"}, NewNames: []string{"b"}}, "1 new foreign key(s) bad", "new: b"},
		{model.Finding{Title: "2 redundant index(es) · 9 GiB", Objects: []string{"a", "b"}, NewObjects: []string{"b"}, NewNames: []string{"b"}}, "1 new redundant index(es)", "new: b"},
		{model.Finding{Title: "2 redundant index(es) · 9 GiB", Objects: []string{"a", "b"}, NewObjects: []string{"a", "b"}, NewNames: []string{"a", "b"}}, "2 redundant index(es) · 9 GiB", "new: a, b"},
		{model.Finding{Title: "autovacuum is DISABLED on 2 table(s)", Objects: []string{"a", "b"}, NewObjects: []string{"b"}, NewNames: []string{"b"}}, "autovacuum is DISABLED on 2 table(s) (1 of 2 new)", "new: b"},
		{model.Finding{Title: "13 table(s) bad", Objects: many}, "13 table(s) bad", "t0, t1, t2, t3, t4, t5, t6, t7, t8, t9 and 3 more"},
		{model.Finding{Title: "2 foreign key(s) bad", Objects: []string{"a", "a"}, RowKeys: []string{"x", "y"}}, "2 foreign key(s) bad", "a (x), a (y)"},
		{model.Finding{Title: "a collation changed", RowKeys: []string{"x", "y"}, NewNames: []string{"y"}}, "a collation changed", "new: y"},
		{model.Finding{Title: "WAL archiving is off"}, "WAL archiving is off", ""},
	} {
		if got := headline(&c.f); got != c.title {
			t.Errorf("headline %q, want %q", got, c.title)
		}
		if got := objectNames(&c.f); got != c.names {
			t.Errorf("names %q, want %q", got, c.names)
		}
	}
}
