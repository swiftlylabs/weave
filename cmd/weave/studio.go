package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/swiftlylabs/weave/pg/schema"
)

//go:embed studio.html
var studioPage []byte

func (k *kit) studio(ctx context.Context, addr string) error {
	db, err := k.connect(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	token := rand.Text()
	srv := &http.Server{Handler: studioHandler(db, append([]string{""}, k.cfg.Schemas...), token), ReadHeaderTimeout: 10 * time.Second}
	k.printf("weave studio: http://%s/?token=%s\n", ln.Addr(), token)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// studioHandler serves the page and a JSON API over the live database. Every API call needs the token printed at
// start, and the Host header must name this machine, so other web pages cannot reach the database through it.
func studioHandler(db *pgxpool.Pool, schemas []string, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; script-src 'unsafe-inline'; style-src 'unsafe-inline'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Write(studioPage)
	})
	api := func(fn func(r *http.Request, s schema.Schema) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Weave-Token")), []byte(token)) != 1 {
				http.Error(w, "missing or wrong token", http.StatusUnauthorized)
				return
			}
			s, err := schema.Introspect(r.Context(), db, schemas...)
			var out any
			if err == nil {
				out, err = fn(r, s)
			}
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				out = map[string]string{"error": err.Error()}
			}
			json.NewEncoder(w).Encode(out)
		}
	}
	mux.HandleFunc("GET /api/schema", api(func(r *http.Request, s schema.Schema) (any, error) { return s, nil }))
	mux.HandleFunc("GET /api/rows", api(func(r *http.Request, s schema.Schema) (any, error) {
		t, err := tableParam(r, s)
		if err != nil {
			return nil, err
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit = min(max(limit, 1), 500)
		order := t.PrimaryKey
		if c := r.URL.Query().Get("order"); c != "" {
			if t.Column(c) == nil {
				return nil, fmt.Errorf("no column %q", c)
			}
			order = []string{c}
		}
		dir := " ASC"
		if r.URL.Query().Get("dir") == "desc" {
			dir = " DESC"
		}
		orderBy := ""
		if len(order) > 0 {
			quoted := make([]string, len(order))
			for i, c := range order {
				quoted[i] = "t." + schema.Quote(c) + dir
			}
			orderBy = " ORDER BY " + strings.Join(quoted, ", ")
		}
		where, args, err := filter(t, r.URL.Query())
		if err != nil {
			return nil, err
		}
		var total int64
		if err := db.QueryRow(r.Context(), "SELECT count(*) FROM "+t.QName()+" t"+where, args...).Scan(&total); err != nil {
			return nil, err
		}
		n := len(args)
		rows, err := jsonRows(r.Context(), db, "SELECT to_jsonb(t) FROM "+t.QName()+" t"+where+orderBy+
			fmt.Sprintf(" LIMIT $%d OFFSET $%d", n+1, n+2), append(args, limit, max(offset, 0))...)
		return map[string]any{"rows": rows, "total": total}, err
	}))
	mux.HandleFunc("POST /api/sql", api(func(r *http.Request, s schema.Schema) (any, error) {
		var body struct {
			SQL string `json:"sql"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&body); err != nil {
			return nil, err
		}
		if strings.TrimSpace(body.SQL) == "" {
			return nil, errors.New("type a statement to run")
		}
		return runSQL(r.Context(), db, body.SQL)
	}))
	mux.HandleFunc("POST /api/rows", api(func(r *http.Request, s schema.Schema) (any, error) {
		t, body, err := writeParams(r, s)
		if err != nil {
			return nil, err
		}
		cols, err := columns(t, body.Values)
		if err != nil {
			return nil, err
		}
		if len(cols) == 0 {
			return jsonRows(r.Context(), db, "INSERT INTO "+t.QName()+" AS t DEFAULT VALUES RETURNING to_jsonb(t)")
		}
		return jsonRows(r.Context(), db, "INSERT INTO "+t.QName()+" AS t ("+cols+") SELECT "+cols+
			" FROM jsonb_populate_record(NULL::"+t.QName()+", $1) RETURNING to_jsonb(t)", body.Values)
	}))
	mux.HandleFunc("PATCH /api/rows", api(func(r *http.Request, s schema.Schema) (any, error) {
		t, body, err := writeParams(r, s)
		if err != nil {
			return nil, err
		}
		cols, err := columns(t, body.Values)
		if err != nil || cols == "" {
			return nil, cmpErr(err, "nothing to update")
		}
		where, err := pkWhere(t, body.Key, 2)
		if err != nil {
			return nil, err
		}
		return jsonRows(r.Context(), db, "UPDATE "+t.QName()+" AS t SET ("+cols+") = (SELECT "+cols+
			" FROM jsonb_populate_record(NULL::"+t.QName()+", $1))"+where+" RETURNING to_jsonb(t)", body.Values, body.Key)
	}))
	mux.HandleFunc("DELETE /api/rows", api(func(r *http.Request, s schema.Schema) (any, error) {
		t, body, err := writeParams(r, s)
		if err != nil {
			return nil, err
		}
		where, err := pkWhere(t, body.Key, 1)
		if err != nil {
			return nil, err
		}
		return jsonRows(r.Context(), db, "DELETE FROM "+t.QName()+" AS t"+where+" RETURNING to_jsonb(t)", body.Key)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "localhost" && net.ParseIP(host) == nil {
			http.Error(w, "studio only answers on localhost or an IP address", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type writeBody struct {
	Key    map[string]any `json:"key"`
	Values map[string]any `json:"values"`
}

func tableParam(r *http.Request, s schema.Schema) (*schema.Table, error) {
	key := r.URL.Query().Get("table")
	for i := range s.Tables {
		if s.Tables[i].Key() == key {
			return &s.Tables[i], nil
		}
	}
	return nil, fmt.Errorf("no table %q", key)
}

func writeParams(r *http.Request, s schema.Schema) (*schema.Table, writeBody, error) {
	var body writeBody
	t, err := tableParam(r, s)
	if err == nil {
		err = json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&body)
	}
	return t, body, err
}

func columns(t *schema.Table, values map[string]any) (string, error) {
	var cols []string
	for name := range values {
		if t.Column(name) == nil {
			return "", fmt.Errorf("no column %q", name)
		}
	}
	for _, c := range t.Columns {
		if _, ok := values[c.Name]; ok {
			cols = append(cols, schema.Quote(c.Name))
		}
	}
	return strings.Join(cols, ", "), nil
}

func pkWhere(t *schema.Table, key map[string]any, param int) (string, error) {
	if len(t.PrimaryKey) == 0 {
		return "", errors.New("the table has no primary key, so rows cannot be told apart")
	}
	for _, c := range t.PrimaryKey {
		if _, ok := key[c]; !ok {
			return "", fmt.Errorf("key needs %q", c)
		}
	}
	cols := make([]string, len(t.PrimaryKey))
	for i, c := range t.PrimaryKey {
		cols[i] = schema.Quote(c)
	}
	list := strings.Join(cols, ", ")
	return fmt.Sprintf(" WHERE (%s) = (SELECT %s FROM jsonb_populate_record(NULL::%s, $%d))", qualify(cols), list, t.QName(), param), nil
}

func qualify(cols []string) string {
	q := slices.Clone(cols)
	for i := range q {
		q[i] = "t." + q[i]
	}
	return strings.Join(q, ", ")
}

func jsonRows(ctx context.Context, db schema.DB, sql string, args ...any) ([]json.RawMessage, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var row json.RawMessage
		if err := rows.Scan(&row); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// filter turns the where (a column), op and value query parameters into a WHERE clause on alias t. A compared value is
// cast to the column's type by jsonb_populate_record, as writes are, so user text never becomes SQL.
func filter(t *schema.Table, q url.Values) (string, []any, error) {
	col := q.Get("where")
	if col == "" {
		return "", nil, nil
	}
	if t.Column(col) == nil {
		return "", nil, fmt.Errorf("no column %q", col)
	}
	c := "t." + schema.Quote(col)
	switch op := q.Get("op"); op {
	case "null":
		return " WHERE " + c + " IS NULL", nil, nil
	case "notnull":
		return " WHERE " + c + " IS NOT NULL", nil, nil
	case "like", "ilike":
		return " WHERE " + c + "::text " + strings.ToUpper(op) + " $1", []any{q.Get("value")}, nil
	case "=", "<>", "<", ">", "<=", ">=":
		return fmt.Sprintf(" WHERE %s %s (SELECT %s FROM jsonb_populate_record(NULL::%s, $1))", c, op, schema.Quote(col), t.QName()),
			[]any{map[string]any{col: q.Get("value")}}, nil
	}
	return "", nil, fmt.Errorf("unknown operator %q", q.Get("op"))
}

// maxResult caps the rows the SQL tab gets back. The statement itself still runs in full.
const maxResult = 1000

// runSQL runs what the user typed, over the simple protocol: it takes several statements in one call (Postgres runs
// them in one implicit transaction) and returns every value as text, as psql prints it. Like pgAdmin, it answers with
// the last statement's result.
func runSQL(ctx context.Context, pool *pgxpool.Pool, sql string) (any, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	results := conn.Conn().PgConn().Exec(ctx, sql)
	defer results.Close()
	out := map[string]any{"columns": []string{}, "rows": [][]*string{}, "truncated": false, "tag": ""}
	for results.NextResult() {
		rr := results.ResultReader()
		cols := []string{}
		for _, f := range rr.FieldDescriptions() {
			cols = append(cols, f.Name)
		}
		rows := [][]*string{}
		truncated := false
		for rr.NextRow() {
			if len(rows) == maxResult {
				truncated = true
				continue
			}
			row := make([]*string, len(cols))
			for i, b := range rr.Values() {
				if b != nil {
					s := string(b)
					row[i] = &s
				}
			}
			rows = append(rows, row)
		}
		tag, err := rr.Close()
		if err != nil {
			return nil, err
		}
		out = map[string]any{"columns": cols, "rows": rows, "truncated": truncated, "tag": tag.String()}
	}
	return out, results.Close()
}

func cmpErr(err error, msg string) error {
	if err != nil {
		return err
	}
	return errors.New(msg)
}
