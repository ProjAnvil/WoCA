module github.com/projanvil/woca/partners

go 1.27.2

// The all module is a meta package: it requires every capability domain so
// `go get github.com/projanvil/woca/partners` pulls the full battery set.
// Import paths are the domain modules' own (partners/<domain>/<impl>);
// this module ships no Go code and only moves when the capability set
// changes — implementation releases happen in the domain modules.
//
// The capability list below is filled in at release time, after the
// domain tags exist (release order: domain tags first, then this
// module's). Local development resolves the domains through the
// workspace go.work use entries; go mod tidy would strip an empty
// requirement list, so this file is maintained by hand on purpose.
//
// require (
// 	github.com/projanvil/woca/partners/memory v0.1.0
// 	github.com/projanvil/woca/partners/perception v0.1.0
// 	github.com/projanvil/woca/partners/sandbox v0.1.0
// 	github.com/projanvil/woca/partners/storage v0.1.0
// )
