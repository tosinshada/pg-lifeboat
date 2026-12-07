// Package e2e holds the end-to-end tests. They are compiled only with the
// e2e build tag and run the container image (PGL_TEST_IMAGE, default
// pg-lifeboat:dev) against PostgreSQL and S3 test servers on a Docker
// network:
//
//	go test -tags e2e ./internal/e2e/
//
// PGL_TEST_PG_MAJOR selects the source server's major version (default the
// newest supported) and PGL_TEST_PG_TARGET_MAJOR the target's for the
// cross-version test, which is skipped when it is unset.
package e2e
