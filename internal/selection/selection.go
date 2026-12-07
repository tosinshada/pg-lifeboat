package selection

import (
	"errors"
	"fmt"
	"strings"

	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
)

// ManagedServiceDatabases are system databases created by managed PostgreSQL
// services. They are skipped in "all" mode but may be named explicitly.
var ManagedServiceDatabases = []string{"rdsadmin", "cloudsqladmin", "azure_maintenance", "azure_sys"}

// ErrNothingSelected is returned when the rules leave no databases.
var ErrNothingSelected = errors.New("no databases are selected")

// Rules are the database selection settings.
type Rules struct {
	// All selects every eligible database; otherwise Names are selected.
	All bool
	// Names are matched case-sensitively.
	Names []string
	// Exclude names are removed in both modes.
	Exclude []string
}

// Select applies rules to a listing. The result keeps the listing's order,
// which is by name.
func Select(listing []pgserver.Database, rules Rules) ([]pgserver.Database, error) {
	excluded := set(rules.Exclude)
	var selected []pgserver.Database

	if rules.All {
		managed := set(ManagedServiceDatabases)
		for _, db := range listing {
			if db.IsTemplate || !db.AllowConn || managed[db.Name] || excluded[db.Name] {
				continue
			}
			selected = append(selected, db)
		}
	} else {
		byName := make(map[string]pgserver.Database, len(listing))
		for _, db := range listing {
			byName[db.Name] = db
		}
		wanted := make(map[string]bool, len(rules.Names))
		var problems []string
		for _, name := range rules.Names {
			if excluded[name] || wanted[name] {
				continue
			}
			db, ok := byName[name]
			switch {
			case !ok:
				problems = append(problems, name+" does not exist")
			case db.IsTemplate:
				problems = append(problems, name+" is a template")
			case !db.AllowConn:
				problems = append(problems, name+" does not allow connections")
			default:
				wanted[name] = true
			}
		}
		if len(problems) > 0 {
			return nil, fmt.Errorf("selected databases are not available: %s", strings.Join(problems, "; "))
		}
		for _, db := range listing {
			if wanted[db.Name] {
				selected = append(selected, db)
			}
		}
	}

	if len(selected) == 0 {
		return nil, ErrNothingSelected
	}
	return selected, nil
}

func set(names []string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}
