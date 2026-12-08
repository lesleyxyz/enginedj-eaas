package enginedb

import (
	"database/sql/driver"
	"fmt"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
)

// Engine DJ matches SEARCH_QUERY_FIELD_DATE_ADDED against
// strftime('%d/%m/%Y', datetime(dateAdded, 'unixepoch', 'localtime')),
// i.e. in the time zone of the computer it runs on. SQLite's 'localtime'
// follows the process environment in ways that differ between platforms, so
// this package uses the same expression with the zone made explicit
// (Options.Location): the SQL function enginedb_local_day(dateAdded, zone).

const localDayFunc = "enginedb_local_day"

var (
	zones    sync.Map // zone key -> *time.Location
	zoneSeen atomic.Int64
)

func init() {
	sqlite.MustRegisterDeterministicScalarFunction(localDayFunc, 2, localDay)
}

// registerZone makes loc available to enginedb_local_day under a key that
// is safe to inline in SQL.
func registerZone(loc *time.Location) string {
	key := fmt.Sprintf("zone%d", zoneSeen.Add(1))
	zones.Store(key, loc)
	return key
}

// localDay renders a unix time as dd/mm/YYYY in a registered zone; NULL and
// values datetime() rejects give NULL (which never matches).
func localDay(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	var sec float64
	switch v := args[0].(type) {
	case int64:
		sec = float64(v)
	case float64:
		sec = v
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, nil
		}
		sec = f
	default:
		return nil, nil
	}
	key, _ := args[1].(string)
	loc, ok := zones.Load(key)
	if !ok || math.IsNaN(sec) || math.Abs(sec) > 2.5e11 {
		return nil, nil
	}
	t := time.Unix(int64(math.Floor(sec)), 0).In(loc.(*time.Location))
	if t.Year() < 0 || t.Year() > 9999 {
		return nil, nil
	}
	return t.Format("02/01/2006"), nil
}
