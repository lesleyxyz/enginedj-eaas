package server

import (
	"context"
	"sync"

	networktrustv1 "enginedj-eaas/gen/networktrust/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// TrustRequest is a CreateTrust call as Engine DJ sees it.
type TrustRequest struct {
	// DeviceID is CreateTrustRequest.ed25519_pk. Despite the name, Engine OS
	// sends its brace-less device UUID and Engine DJ never decodes it.
	DeviceID   string
	DeviceName string
	// WireGuardPort is sent by nobody and ignored by Engine DJ.
	WireGuardPort uint32
	// Peer is the caller's "ip:port".
	Peer string
}

// TrustDecision is the answer to a TrustRequest.
type TrustDecision int

const (
	Grant TrustDecision = iota + 1
	Deny
	// Busy answers CreateTrustBusy. Engine DJ never sends it; players treat
	// it as a failed pairing.
	Busy
)

// TrustPolicy decides CreateTrust requests. Decide may block (Engine DJ waits
// for a person indefinitely); it must return when ctx is cancelled, which
// happens when the caller gives up or a newer request from the same device
// supersedes this one.
type TrustPolicy interface {
	Decide(ctx context.Context, req TrustRequest) TrustDecision
}

// TrustFunc adapts a function to TrustPolicy.
type TrustFunc func(ctx context.Context, req TrustRequest) TrustDecision

func (f TrustFunc) Decide(ctx context.Context, req TrustRequest) TrustDecision { return f(ctx, req) }

// AcceptAll grants every request immediately.
var AcceptAll TrustPolicy = TrustFunc(func(context.Context, TrustRequest) TrustDecision { return Grant })

// DenyAll denies every request immediately.
var DenyAll TrustPolicy = TrustFunc(func(context.Context, TrustRequest) TrustDecision { return Deny })

// trustService implements networktrust.v1 with Engine DJ's queueing: one
// decision at a time; a newer request with the same device id cancels the
// pending one (which then ends with CANCELLED); nothing is persisted and
// nothing is enforced on library calls.
type trustService struct {
	networktrustv1.UnimplementedNetworkTrustServiceServer
	policy TrustPolicy

	mu      sync.Mutex
	pending map[string]*pendingTrust
	turn    chan struct{} // capacity 1: the single decision slot
}

type pendingTrust struct{ cancel context.CancelFunc }

func newTrustService(policy TrustPolicy) *trustService {
	t := &trustService{policy: policy, pending: map[string]*pendingTrust{}, turn: make(chan struct{}, 1)}
	t.turn <- struct{}{}
	return t
}

func (t *trustService) CreateTrust(ctx context.Context, req *networktrustv1.CreateTrustRequest) (*networktrustv1.CreateTrustResponse, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	device := req.GetEd25519Pk()
	mine := &pendingTrust{cancel: cancel}

	t.mu.Lock()
	if previous, ok := t.pending[device]; ok {
		previous.cancel() // superseded: the older call ends CANCELLED
	}
	t.pending[device] = mine
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		if t.pending[device] == mine { // a newer call may have replaced us
			delete(t.pending, device)
		}
		t.mu.Unlock()
	}()

	select {
	case <-t.turn:
	case <-ctx.Done():
		return nil, status.Error(codes.Canceled, "")
	}
	decision := t.policy.Decide(ctx, TrustRequest{
		DeviceID:      device,
		DeviceName:    req.GetDeviceName(),
		WireGuardPort: req.GetWireguardPort(),
		Peer:          peerAddress(ctx),
	})
	t.turn <- struct{}{}

	if ctx.Err() != nil {
		return nil, status.Error(codes.Canceled, "")
	}
	switch decision {
	case Grant:
		return &networktrustv1.CreateTrustResponse{Response: &networktrustv1.CreateTrustResponse_Granted{Granted: &networktrustv1.CreateTrustGranted{}}}, nil
	case Deny:
		return &networktrustv1.CreateTrustResponse{Response: &networktrustv1.CreateTrustResponse_Denied{Denied: &networktrustv1.CreateTrustDenied{}}}, nil
	case Busy:
		return &networktrustv1.CreateTrustResponse{Response: &networktrustv1.CreateTrustResponse_Busy{Busy: &networktrustv1.CreateTrustBusy{
			Reason: networktrustv1.CreateTrustBusyReason_CREATE_TRUST_BUSY_REASON_HANDLING_ANOTHER_REQUEST,
		}}}, nil
	default:
		return nil, status.Error(codes.Canceled, "")
	}
}

func peerAddress(ctx context.Context) string {
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		return p.Addr.String()
	}
	return ""
}

func registerTrust(s *grpc.Server, policy TrustPolicy) *trustService {
	t := newTrustService(policy)
	networktrustv1.RegisterNetworkTrustServiceServer(s, t)
	return t
}
