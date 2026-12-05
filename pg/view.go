package pg

import (
	"fmt"

	"github.com/swiftlylabs/weave/pg/schema"
)

func ViewSQL(name string, q Statement) (string, error) {
	sql, args := q.SQL()
	if len(args) > 0 {
		return "", fmt.Errorf("weave: view %s has %d parameters; views cannot take them, write it in SQL", name, len(args))
	}
	return "CREATE VIEW " + schema.Quote(name) + " AS " + sql, nil
}
