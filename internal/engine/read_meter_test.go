package engine

import (
	"context"
	"database/sql/driver"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/store"
	"modernc.org/sqlite"
)

// Store uses QueryContext, not explicit prepared statements. Exec scans and
// prepared statements are outside this meter. Count results crossing the SQLite/Go boundary, including metadata-only
// queries. A scalar aggregate or LIKE can still scan more rows inside SQLite.
// Bytes are logical values (8 for numbers), not page reads or allocations.
type archiveReads struct{ Rows, Bytes, MediaBytes, QueryPages int64 }

type archiveMeter struct {
	sync.Mutex
	totals archiveReads
}

func (m *archiveMeter) snapshot() archiveReads {
	m.Lock()
	defer m.Unlock()
	return m.totals
}

func (m *archiveMeter) reset() {
	m.Lock()
	defer m.Unlock()
	m.totals = archiveReads{}
}

func openMeasuredArchive(t *testing.T, path string) (*store.Store, *archiveMeter) {
	t.Helper()
	meter := new(archiveMeter)
	st, err := store.OpenWithConnector(path, func(dsn string) (driver.Connector, error) {
		c, err := sqlite.NewConnector(dsn)
		return archiveConnector{c, meter}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, meter
}

type archiveConnector struct {
	driver.Connector
	meter *archiveMeter
}

func (c archiveConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return archiveConn{conn.(sqliteConn), c.meter}, nil
}

type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ExecerContext
	driver.QueryerContext
	driver.SessionResetter
	driver.Validator
	sqlite.DBStatus
}

type archiveConn struct {
	sqliteConn
	meter *archiveMeter
}

func (c archiveConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	before := queryPages(c)
	rows, err := c.sqliteConn.QueryContext(ctx, q, args)
	if err != nil {
		return nil, err
	}
	return &archiveRows{Rows: rows, meter: c.meter, columns: rows.Columns(), conn: c, before: before}, nil
}

type archiveRows struct {
	driver.Rows
	meter   *archiveMeter
	columns []string
	conn    archiveConn
	before  int64
}

// Include pager work even when a query returns a single aggregate or no hits.
// Sample only while database/sql has the physical connection checked out.
func queryPages(c sqlite.DBStatus) int64 {
	var pages int64
	for _, op := range []sqlite.DBStatusOp{sqlite.DBStatusCacheHit, sqlite.DBStatusCacheMiss} {
		n, _, err := c.Status(op, false)
		if err != nil {
			panic(err)
		}
		pages += int64(n)
	}
	return pages
}

func (r *archiveRows) Close() error {
	err := r.Rows.Close()
	pages := queryPages(r.conn) - r.before
	r.meter.Lock()
	r.meter.totals.QueryPages += pages
	r.meter.Unlock()
	return err
}

func (r *archiveRows) Next(values []driver.Value) error {
	if err := r.Rows.Next(values); err != nil {
		return err
	}
	var bytes, media int64
	for i, v := range values {
		var n int64
		switch x := v.(type) {
		case nil:
			continue
		case string:
			n = int64(len(x))
		case []byte:
			n = int64(len(x))
		default:
			n = 8
		}
		bytes += n
		if r.columns[i] == "images" || r.columns[i] == "audio" {
			media += n
		}
	}
	r.meter.Lock()
	r.meter.totals.Rows++
	r.meter.totals.Bytes += bytes
	r.meter.totals.MediaBytes += media
	r.meter.Unlock()
	return nil
}

func TestArchiveMeterSeesScanWithoutResults(t *testing.T) {
	st, meter := openMeasuredArchive(t, ":memory:")
	defer st.Close()
	ctx := t.Context()
	id, err := st.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	batch := make([]store.Message, 256)
	for i := range batch {
		batch[i] = store.Message{Role: "user", Text: strings.Repeat("a", 1024)}
	}
	if _, err := st.AppendBatch(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	meter.reset()
	if _, err := st.RecallSearch(ctx, "missing", id, id, 1); err != nil {
		t.Fatal(err)
	}
	if got := meter.snapshot(); got.Rows != 0 || got.QueryPages < 10 {
		t.Fatalf("expected a multi-page scan without a returned row: %+v", got)
	}
}
