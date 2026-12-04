package pg

import (
	"fmt"

	"github.com/swiftlylabs/weave/pg/schema"
)

// ViewSQL returns the CREATE VIEW statement for a query, to paste into a migration. A view cannot take parameters,
// so a query with arguments is refused: write those views in SQL.
func ViewSQL(name string, q Statement) (string, error) {
	sql, args := q.SQL()
	if len(args) > 0 {
		return "", fmt.Errorf("weave: view %s has %d parameters; views cannot take them, write it in SQL", name, len(args))
	}
	return "CREATE VIEW " + schema.Quote(name) + " AS " + sql, nil
}
