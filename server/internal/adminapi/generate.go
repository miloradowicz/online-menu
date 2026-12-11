// Package adminapi is the admin API's code, generated from api/admin.yaml (SPEC §14.2): its types and
// the strict server interface the server implements, by oapi-codegen, and the operation → role table
// (roles.gen.go), by genroles. Don't edit the .gen.go files; change the definition and run
// `go generate ./...` in server/. CI fails when they disagree.
package adminapi

//go:generate go tool oapi-codegen -config oapi-codegen.yaml ../../../api/admin.yaml
//go:generate go run ./genroles ../../../api/admin.yaml roles.gen.go
