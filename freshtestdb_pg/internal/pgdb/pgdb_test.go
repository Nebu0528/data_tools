package pgdb

import (
	"strings"
	"testing"
)

func TestWithDatabase(t *testing.T) {
	got, err := WithDatabase("postgres://u:p@h:5432/postgres?sslmode=disable", "freshtestdb_x_1")
	if err != nil || !strings.HasSuffix(got, "/freshtestdb_x_1?sslmode=disable") {
		t.Errorf("got %s, %v", got, err) // query options like sslmode must be kept
	}
}
