package mvmdworkspace

import (
	"bytes"
	"context"
	"io"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	mvmd "github.com/garamsh/mvmd/lib/runtimeapi/v1alpha2"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
)

// fakeMvmd is mvmd's runtime API in memory, holding the rules of runtime-api.md the provider
// meets: identifiers, states, the fencing deadline, held disks, the annotation bound and the
// network policy. Its WriteFile makes directories, as mvmd's does from mvmd#854 on. A call it
// does not implement panics.
type fakeMvmd struct {
	mvmd.RuntimeServiceClient

	mu        sync.Mutex
	machines  map[string]*fakeMachine
	disks     map[string]*fakeDisk
	snapshots map[string]*fakeSnapshot
	renewal   uint64
	length    time.Duration
	// startFails fails the next StartMachine.
	startFails bool
	// pulls counts PullImage, the first call of a Create that makes anything.
	pulls int
}

type fakeMachine struct {
	request *mvmd.CreateMachineRequest
	state   mvmd.MachineState
	address string
	root    map[string][]byte
	execs   map[string]*fakeExec
}

type fakeDisk struct {
	size  uint64
	files map[string][]byte
}

type fakeSnapshot struct {
	disk  string
	size  uint64
	files map[string][]byte
}

type fakeExec struct {
	stdout []byte
	code   int32
}

func newFake() *fakeMvmd {
	return &fakeMvmd{machines: map[string]*fakeMachine{}, disks: map[string]*fakeDisk{}, snapshots: map[string]*fakeSnapshot{}}
}

var gateway = netip.MustParseAddr("10.200.0.1")

// newTestProvider returns a provider over f that writes files, as it will over a mvmd with
// mvmd#854, and dials the Machines f's policy admits to an echo.
func newTestProvider(t *testing.T, f *fakeMvmd, place string) *Provider {
	t.Helper()
	p := newProvider(Config{Place: place, Gateway: gateway, RootDiskBytes: 1 << 30}, f)
	p.writes = true
	p.dialer = f.dial

	return p
}

func fail(kind mvmd.OutcomeKind, reason string) error { return mvmd.NewError(kind, reason) }

var (
	errNotFound     = fail(mvmd.OutcomeKind_OUTCOME_KIND_NOT_FOUND, "not found")
	errConflict     = fail(mvmd.OutcomeKind_OUTCOME_KIND_CONFLICT, "identifier in use")
	errPrecondition = fail(mvmd.OutcomeKind_OUTCOME_KIND_PRECONDITION_FAILED, "state does not allow it")
	errRejected     = fail(mvmd.OutcomeKind_OUTCOME_KIND_REJECTED, "invalid")
)

func (f *fakeMvmd) PullImage(context.Context, *mvmd.PullImageRequest, ...grpc.CallOption) (*mvmd.PullImageResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls++

	return &mvmd.PullImageResponse{}, nil
}

func (f *fakeMvmd) CreateDisk(_ context.Context, r *mvmd.CreateDiskRequest, _ ...grpc.CallOption) (*mvmd.CreateDiskResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, held := f.disks[r.GetDiskId()]; held {
		return nil, errConflict
	}
	disk := &fakeDisk{size: r.GetSizeBytes(), files: map[string][]byte{}}
	if from := r.GetFromSnapshotId(); from != "" {
		s, found := f.snapshots[from]
		if !found {
			return nil, errNotFound
		}
		if r.GetSizeBytes() < s.size {
			return nil, errRejected
		}
		disk.files = maps.Clone(s.files)
	}
	f.disks[r.GetDiskId()] = disk

	return &mvmd.CreateDiskResponse{}, nil
}

func (f *fakeMvmd) DeleteDisk(_ context.Context, r *mvmd.DeleteDiskRequest, _ ...grpc.CallOption) (*mvmd.DeleteDiskResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.machines {
		for _, d := range m.request.GetDisks() {
			if d.GetDiskId() == r.GetDiskId() {
				return nil, errPrecondition
			}
		}
	}
	delete(f.disks, r.GetDiskId())

	return &mvmd.DeleteDiskResponse{}, nil
}

func (f *fakeMvmd) CreateMachine(_ context.Context, r *mvmd.CreateMachineRequest, _ ...grpc.CallOption) (*mvmd.CreateMachineResponse, error) {
	if err := r.Validate(); err != nil {
		return nil, errRejected
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	size := 0
	for k, v := range r.GetAnnotations() {
		size += len(k) + len(v)
	}
	if size > 16384 || r.GetResources().GetMemoryBytes()%(2<<20) != 0 {
		return nil, errRejected
	}
	if _, held := f.machines[r.GetMachineId()]; held {
		return nil, errConflict
	}
	for _, d := range r.GetDisks() {
		if _, found := f.disks[d.GetDiskId()]; !found {
			return nil, errNotFound
		}
	}
	request, _ := proto.Clone(r).(*mvmd.CreateMachineRequest)
	f.machines[r.GetMachineId()] = &fakeMachine{
		request: request,
		state:   mvmd.MachineState_MACHINE_STATE_CREATED,
		address: "10.200.0." + strconv.Itoa(len(f.machines)+2),
		root:    map[string][]byte{},
		execs:   map[string]*fakeExec{},
	}

	return &mvmd.CreateMachineResponse{}, nil
}

func (f *fakeMvmd) machine(id string) (*fakeMachine, error) {
	m, found := f.machines[id]
	if !found {
		return nil, errNotFound
	}

	return m, nil
}

func (f *fakeMvmd) StartMachine(_ context.Context, r *mvmd.StartMachineRequest, _ ...grpc.CallOption) (*mvmd.StartMachineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.machine(r.GetMachineId())
	if err != nil {
		return nil, err
	}
	if f.renewal == 0 {
		return nil, errPrecondition
	}
	if f.startFails {
		f.startFails = false

		return nil, fail(mvmd.OutcomeKind_OUTCOME_KIND_FAILED, "boot failed")
	}
	m.state = mvmd.MachineState_MACHINE_STATE_RUNNING

	return &mvmd.StartMachineResponse{}, nil
}

func (f *fakeMvmd) StopMachine(_ context.Context, r *mvmd.StopMachineRequest, _ ...grpc.CallOption) (*mvmd.StopMachineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.machine(r.GetMachineId())
	if err != nil {
		return nil, err
	}
	if m.state == mvmd.MachineState_MACHINE_STATE_RUNNING {
		m.state = mvmd.MachineState_MACHINE_STATE_STOPPED
		m.root = map[string][]byte{}
	}

	return &mvmd.StopMachineResponse{}, nil
}

func (f *fakeMvmd) DeleteMachine(_ context.Context, r *mvmd.DeleteMachineRequest, _ ...grpc.CallOption) (*mvmd.DeleteMachineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, found := f.machines[r.GetMachineId()]; found && m.state == mvmd.MachineState_MACHINE_STATE_RUNNING {
		return nil, errPrecondition
	}
	delete(f.machines, r.GetMachineId())

	return &mvmd.DeleteMachineResponse{}, nil
}

func (m *fakeMachine) answer() *mvmd.Machine {
	return &mvmd.Machine{
		Id: m.request.GetMachineId(), State: m.state, Addresses: []string{m.address},
		Annotations: maps.Clone(m.request.GetAnnotations()),
	}
}

func (f *fakeMvmd) InspectMachine(_ context.Context, r *mvmd.InspectMachineRequest, _ ...grpc.CallOption) (*mvmd.InspectMachineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.machine(r.GetMachineId())
	if err != nil {
		return nil, err
	}

	return &mvmd.InspectMachineResponse{Machine: m.answer()}, nil
}

func (f *fakeMvmd) ListMachines(context.Context, *mvmd.ListMachinesRequest, ...grpc.CallOption) (*mvmd.ListMachinesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := &mvmd.ListMachinesResponse{}
	for _, id := range slices.Backward(slices.Sorted(maps.Keys(f.machines))) {
		res.Machines = append(res.Machines, f.machines[id].answer())
	}

	return res, nil
}

func (f *fakeMvmd) SnapshotDisk(_ context.Context, r *mvmd.SnapshotDiskRequest, _ ...grpc.CallOption) (*mvmd.SnapshotDiskResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, found := f.disks[r.GetDiskId()]
	if !found {
		return nil, errNotFound
	}
	if _, held := f.snapshots[r.GetSnapshotId()]; held {
		return nil, errConflict
	}
	f.snapshots[r.GetSnapshotId()] = &fakeSnapshot{disk: r.GetDiskId(), size: d.size, files: maps.Clone(d.files)}

	return &mvmd.SnapshotDiskResponse{DiskSnapshot: &mvmd.DiskSnapshot{Id: r.GetSnapshotId(), DiskId: r.GetDiskId(), SizeBytes: d.size}}, nil
}

func (f *fakeMvmd) ListDiskSnapshots(context.Context, *mvmd.ListDiskSnapshotsRequest, ...grpc.CallOption) (*mvmd.ListDiskSnapshotsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := &mvmd.ListDiskSnapshotsResponse{}
	for id, s := range f.snapshots {
		res.DiskSnapshots = append(res.DiskSnapshots, &mvmd.DiskSnapshot{Id: id, DiskId: s.disk, SizeBytes: s.size})
	}

	return res, nil
}

func (f *fakeMvmd) DeleteDiskSnapshot(_ context.Context, r *mvmd.DeleteDiskSnapshotRequest, _ ...grpc.CallOption) (*mvmd.DeleteDiskSnapshotResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.snapshots, r.GetSnapshotId())

	return &mvmd.DeleteDiskSnapshotResponse{}, nil
}

// files returns where the file at path lives: the mounted data disk, or the root disk.
func (f *fakeMvmd) files(id, path string) (map[string][]byte, error) {
	m, err := f.machine(id)
	if err != nil {
		return nil, err
	}
	if m.state != mvmd.MachineState_MACHINE_STATE_RUNNING {
		return nil, errPrecondition
	}
	for _, d := range m.request.GetDisks() {
		if strings.HasPrefix(path, d.GetMountPath()+"/") {
			return f.disks[d.GetDiskId()].files, nil
		}
	}

	return m.root, nil
}

// Exec runs the conformance image's true, false and cat.
func (f *fakeMvmd) Exec(_ context.Context, r *mvmd.ExecRequest, _ ...grpc.CallOption) (*mvmd.ExecResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.machine(r.GetMachineId())
	if err != nil {
		return nil, err
	}
	if m.state != mvmd.MachineState_MACHINE_STATE_RUNNING {
		return nil, errPrecondition
	}
	run := &fakeExec{}
	switch command := r.GetCommand(); command[0] {
	case "true":
	case "cat":
		for _, path := range command[1:] {
			files, err := f.files(r.GetMachineId(), path)
			if err != nil {
				return nil, err
			}
			run.stdout = append(run.stdout, files[path]...)
		}
	default:
		run.code = 1
	}
	m.execs[r.GetExecId()] = run

	return &mvmd.ExecResponse{}, nil
}

type fakeStream[T any] struct {
	grpc.ClientStream
	parts []*T
}

func (s *fakeStream[T]) Recv() (*T, error) {
	if len(s.parts) == 0 {
		return nil, io.EOF
	}
	part := s.parts[0]
	s.parts = s.parts[1:]

	return part, nil
}

func (f *fakeMvmd) ReadExecOutput(_ context.Context, r *mvmd.ReadExecOutputRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[mvmd.ReadExecOutputResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run := f.machines[r.GetMachineId()].execs[r.GetExecId()]

	return &fakeStream[mvmd.ReadExecOutputResponse]{parts: []*mvmd.ReadExecOutputResponse{
		{Part: &mvmd.ReadExecOutputResponse_Chunk{Chunk: &mvmd.OutputChunk{Stream: mvmd.OutputStream_OUTPUT_STREAM_STDOUT, Data: run.stdout}}},
		{Part: &mvmd.ReadExecOutputResponse_Record{Record: &mvmd.ExecRecord{Status: mvmd.ExecStatus_EXEC_STATUS_EXITED, ExitCode: run.code}}},
	}}, nil
}

type failedStream struct {
	grpc.ClientStream
	err error
}

func (s failedStream) Recv() (*mvmd.ReadFileResponse, error) { return nil, s.err }

func (f *fakeMvmd) ReadFile(_ context.Context, r *mvmd.ReadFileRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[mvmd.ReadFileResponse], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	files, err := f.files(r.GetMachineId(), r.GetPath())
	if err != nil {
		return failedStream{err: err}, nil
	}
	content, found := files[r.GetPath()]
	if !found {
		return failedStream{err: errNotFound}, nil
	}

	return &fakeStream[mvmd.ReadFileResponse]{parts: []*mvmd.ReadFileResponse{{Chunk: bytes.Clone(content)}}}, nil
}

type fakeWrite struct {
	grpc.ClientStream
	f       *fakeMvmd
	start   *mvmd.WriteFileStart
	content []byte
}

func (w *fakeWrite) Send(r *mvmd.WriteFileRequest) error {
	if start := r.GetStart(); start != nil {
		w.start = start
	}
	w.content = append(w.content, r.GetChunk()...)

	return nil
}

func (w *fakeWrite) CloseAndRecv() (*mvmd.WriteFileResponse, error) {
	w.f.mu.Lock()
	defer w.f.mu.Unlock()
	files, err := w.f.files(w.start.GetMachineId(), w.start.GetPath())
	if err != nil {
		return nil, err
	}
	files[w.start.GetPath()] = w.content

	return &mvmd.WriteFileResponse{}, nil
}

func (f *fakeMvmd) WriteFile(context.Context, ...grpc.CallOption) (grpc.ClientStreamingClient[mvmd.WriteFileRequest, mvmd.WriteFileResponse], error) {
	return &fakeWrite{f: f}, nil
}

func (f *fakeMvmd) InspectDeadline(context.Context, *mvmd.InspectDeadlineRequest, ...grpc.CallOption) (*mvmd.InspectDeadlineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return &mvmd.InspectDeadlineResponse{Status: &mvmd.DeadlineStatus{LastRenewalNumber: f.renewal, Length: durationpb.New(f.length)}}, nil
}

func (f *fakeMvmd) RenewDeadline(_ context.Context, r *mvmd.RenewDeadlineRequest, _ ...grpc.CallOption) (*mvmd.RenewDeadlineResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.GetRenewalNumber() > f.renewal {
		f.renewal, f.length = r.GetRenewalNumber(), r.GetLength().AsDuration()
	}

	return &mvmd.RenewDeadlineResponse{}, nil
}

func (f *fakeMvmd) renewals() (uint64, time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.renewal, f.length
}

// dial answers a connection to a running Machine with an echo where its ingress policy admits the
// gateway to the port, and refuses it otherwise.
func (f *fakeMvmd) dial(_ context.Context, _, address string) (net.Conn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, err
	}
	for _, m := range f.machines {
		if m.address != host || m.state != mvmd.MachineState_MACHINE_STATE_RUNNING {
			continue
		}
		for _, rule := range m.request.GetNetworkPolicy().GetIngress() {
			if !netip.MustParsePrefix(rule.GetPrefix()).Contains(gateway) {
				continue
			}
			for _, r := range rule.GetPorts() {
				if uint32(number) >= r.GetFirst() && uint32(number) <= r.GetLast() {
					client, server := net.Pipe()
					go func() {
						_, _ = io.Copy(server, server)
						_ = server.Close()
					}()

					return client, nil
				}
			}
		}
	}

	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}
}
