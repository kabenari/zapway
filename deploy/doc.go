// Package deploy holds the container build and the compose quickstart stack
// (Dockerfile, docker-compose.yml, helper scripts). It has no Go API: the
// package exists so that deploy_test.go can pin the stack's security
// invariants in `make test`, without a Docker daemon.
package deploy
