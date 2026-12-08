package main

import (
	"google.golang.org/grpc"
	"google.golang.org/protobuf/reflect/protoregistry"
)

var (
	grpcStreamDesc = grpc.StreamDesc{ServerStreams: true}
	protoRegistry  = protoregistry.GlobalTypes
)
