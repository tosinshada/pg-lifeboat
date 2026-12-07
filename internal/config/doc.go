// Package config loads pg-lifeboat's settings from PGL_* environment
// variables (and *_FILE secret files), validates them, reporting every
// problem at once, and keeps secrets out of anything that can be printed.
package config
