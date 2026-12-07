package pgserver

import "testing"

func TestCreateDatabaseSQL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		spec    DatabaseSpec
		noOwner bool
		want    string
	}{
		{
			name: "libc",
			spec: DatabaseSpec{Name: "app", Owner: "app_owner", Encoding: "UTF8", Collate: "en_US.utf8", CType: "en_US.utf8", LocaleProvider: ProviderLibc},
			want: `CREATE DATABASE "app" OWNER "app_owner" TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'en_US.utf8' LC_CTYPE 'en_US.utf8'`,
		},
		{
			name:    "libc without owner",
			spec:    DatabaseSpec{Name: "app", Owner: "app_owner", Encoding: "LATIN1", Collate: "C", CType: "C"},
			noOwner: true,
			want:    `CREATE DATABASE "app" TEMPLATE template0 ENCODING 'LATIN1' LC_COLLATE 'C' LC_CTYPE 'C'`,
		},
		{
			name: "icu with rules",
			spec: DatabaseSpec{Name: "i", Owner: "o", Encoding: "UTF8", Collate: "C", CType: "C", LocaleProvider: ProviderICU, Locale: "und", ICURules: "&a < g"},
			want: `CREATE DATABASE "i" OWNER "o" TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C' LOCALE_PROVIDER icu ICU_LOCALE 'und' ICU_RULES '&a < g'`,
		},
		{
			name: "builtin",
			spec: DatabaseSpec{Name: "b", Owner: "o", Encoding: "UTF8", Collate: "C", CType: "C", LocaleProvider: ProviderBuiltin, Locale: "C.UTF-8"},
			want: `CREATE DATABASE "b" OWNER "o" TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C' LOCALE_PROVIDER builtin BUILTIN_LOCALE 'C.UTF-8'`,
		},
		{
			name: "quotes in names and values",
			spec: DatabaseSpec{Name: `we"ird`, Owner: `o'"wner`, Encoding: "UTF8", Collate: `it's`, CType: `back\slash`},
			want: `CREATE DATABASE "we""ird" OWNER "o'""wner" TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'it''s' LC_CTYPE E'back\\slash'`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := CreateDatabaseSQL(tt.spec, tt.noOwner); got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestDropDatabaseSQL(t *testing.T) {
	t.Parallel()
	if got, want := DropDatabaseSQL(`a"b`), `DROP DATABASE "a""b"`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
