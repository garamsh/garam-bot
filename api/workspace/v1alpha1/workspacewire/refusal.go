package workspacewire

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// ErrorDomain is the domain of the google.rpc.ErrorInfo a refusal carries (WIRE-7).
const ErrorDomain = "workspace.garam.sh"

// refusals is each sentinel's reason and status code (../README.md §The wire).
var refusals = []struct {
	sentinel error
	reason   string
	code     codes.Code
}{
	{v1alpha1.ErrInvalid, "invalid", codes.InvalidArgument},
	{v1alpha1.ErrNotFound, "not-found", codes.NotFound},
	{v1alpha1.ErrSnapshotNotFound, "snapshot-not-found", codes.NotFound},
	{v1alpha1.ErrConflict, "conflict", codes.AlreadyExists},
	{v1alpha1.ErrDeleting, "deleting", codes.FailedPrecondition},
	{v1alpha1.ErrNotRunning, "not-running", codes.FailedPrecondition},
	{v1alpha1.ErrFileNotFound, "file-not-found", codes.NotFound},
	{v1alpha1.ErrUnsupported, "unsupported", codes.Unimplemented},
}

// toStatus is the status a server answers err with.
func toStatus(err error) error {
	for _, r := range refusals {
		if !errors.Is(err, r.sentinel) {
			continue
		}
		s, detailErr := status.New(r.code, err.Error()).WithDetails(&errdetails.ErrorInfo{Domain: ErrorDomain, Reason: r.reason})
		if detailErr != nil {
			return status.Error(codes.Internal, detailErr.Error())
		}

		return s.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}

	return status.Error(codes.Unknown, err.Error())
}

// refusal is a status read back as the sentinel its reason names.
type refusal struct {
	sentinel error
	status   error
}

func (r *refusal) Error() string   { return status.Convert(r.status).Message() }
func (r *refusal) Unwrap() []error { return []error{r.sentinel, r.status} }

// fromStatus is the error a client returns for err, the failure of a call made under ctx. The
// reason alone names a sentinel, never the code: a status with none known matches no sentinel.
func fromStatus(ctx context.Context, err error) error {
	for _, detail := range status.Convert(err).Details() {
		info, ok := detail.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != ErrorDomain {
			continue
		}
		for _, r := range refusals {
			if info.GetReason() == r.reason {
				return &refusal{sentinel: r.sentinel, status: err}
			}
		}
	}
	// A call the caller ended answers as a linked implementation does, with the context's error.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("workspace provider: %w: %w", ctxErr, err)
	}

	return fmt.Errorf("workspace provider: %w", err)
}
