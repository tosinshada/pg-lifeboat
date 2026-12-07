// Package pgserver talks to the PostgreSQL server being backed up: it
// connects with a bounded timeout, reads the server version and lists the
// server's databases with the metadata needed to recreate them.
package pgserver
