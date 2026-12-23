// Package e2e drives the whole system in compose the way the hotel will:
// through pkg/client, with the sink standing in for every provider (PLAN
// §16, §18). The tests carry the e2e build tag, so go test ./... skips them:
//
//	make bench
//	make e2e      # go test -tags e2e -count=1 ./test/e2e/...
//
// Environment: ADMIN_BOOTSTRAP_KEY (required), NOTIFY_API (default
// http://127.0.0.1:8080), NOTIFY_SINK (default http://127.0.0.1:8090).
//
// The tests run one at a time: some turn the sink's and the API's chaos
// knobs, which every test shares.
package e2e
