// Package proto holds the EAAS protobuf schema exactly as compiled into
// Engine DJ 5.1.0: these files are regenerated from the binary's embedded
// FileDescriptorProtos (see re/tools/descdump), keeping the original file
// names, packages, options and declaration order. Go code is generated into
// ../gen with the original go_package options remapped to this module.
package proto

//go:generate protoc -I . --go_out=.. --go_opt=module=enginedj-eaas --go-grpc_out=.. --go-grpc_opt=module=enginedj-eaas --go_opt=Mlibrary.proto=enginedj-eaas/gen/enginelibrary/v1;enginelibraryv1 --go_opt=Mevents.proto=enginedj-eaas/gen/enginelibrary/v1;enginelibraryv1 --go_opt=Mservice.proto=enginedj-eaas/gen/enginelibrary/v1;enginelibraryv1 --go_opt=Mnetwork_trust_service.proto=enginedj-eaas/gen/networktrust/v1;networktrustv1 --go-grpc_opt=Mlibrary.proto=enginedj-eaas/gen/enginelibrary/v1;enginelibraryv1 --go-grpc_opt=Mevents.proto=enginedj-eaas/gen/enginelibrary/v1;enginelibraryv1 --go-grpc_opt=Mservice.proto=enginedj-eaas/gen/enginelibrary/v1;enginelibraryv1 --go-grpc_opt=Mnetwork_trust_service.proto=enginedj-eaas/gen/networktrust/v1;networktrustv1 library.proto events.proto service.proto network_trust_service.proto
