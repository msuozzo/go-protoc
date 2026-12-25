module github.com/msuozzo/go-protoc/e2e

go 1.25.0

require google.golang.org/protobuf v1.36.11

require github.com/msuozzo/go-protoc v0.0.0 // indirect

replace github.com/msuozzo/go-protoc => ..

tool (
	github.com/msuozzo/go-protoc/cmd/protoc
	google.golang.org/protobuf/cmd/protoc-gen-go
)
