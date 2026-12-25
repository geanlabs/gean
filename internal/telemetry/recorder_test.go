package telemetry

import (
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	collector "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/geanlabs/gean/testing/testcollector"
)

func partial(refused int64, message string) *collector.ExportLogsServiceResponse {
	return &collector.ExportLogsServiceResponse{PartialSuccess: &collector.ExportLogsPartialSuccess{
		RejectedLogRecords: refused, ErrorMessage: message,
	}}
}

// The counters say what became of ten records, however the collector answers.
//
// https://github.com/ethDreamer/pq-measurement-spec/blob/main/spec/exporter-health.md
func TestDelivery(t *testing.T) {
	const event, contextEvent = "eth.cl.object_stage", "eth.cl.context"
	unavailable := status.Error(codes.Unavailable, "away")
	for _, tt := range []struct {
		name string
		// answers are to the requests with the ten records.
		answers []*collector.ExportLogsServiceResponse
		// failures is how many of those requests get an error first.
		failures                      int
		requests                      int
		rejected, failed, unconfirmed float64
		errors                        float64
	}{
		{"all taken", nil, 0, 1, 0, 0, 10, 0},
		{"all taken, with an empty partial success", []*collector.ExportLogsServiceResponse{partial(0, "")}, 0, 1, 0, 0, 10, 0},
		{"a warning", []*collector.ExportLogsServiceResponse{partial(0, "careful")}, 0, 1, 0, 0, 10, 0},
		{"one refused", []*collector.ExportLogsServiceResponse{partial(1, "bad")}, 0, 1, 1, 0, 9, 0},
		{"all refused", []*collector.ExportLogsServiceResponse{partial(10, "bad")}, 0, 1, 10, 0, 0, 0},
		{"more refused than sent", []*collector.ExportLogsServiceResponse{partial(11, "bad")}, 0, 1, 0, 10, 0, 1},
		{"less than none refused", []*collector.ExportLogsServiceResponse{partial(-1, "bad")}, 0, 1, 0, 10, 0, 1},
		{"back in time", nil, 1, 2, 0, 0, 10, 1},
		{"away for long", nil, 3, 3, 0, 10, 0, 3},
	} {
		for _, protocol := range []string{"grpc", "http/protobuf"} {
			t.Run(tt.name+" over "+protocol, func(t *testing.T) {
				requests := 0
				c := &testcollector.Collector{Answer: func(request *collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error) {
					if request.ResourceLogs[0].ScopeLogs[0].LogRecords[0].EventName == contextEvent {
						return &collector.ExportLogsServiceResponse{}, nil
					}
					if requests++; requests <= tt.failures {
						return nil, unavailable
					}
					if len(tt.answers) > 0 {
						return tt.answers[0], nil
					}
					return &collector.ExportLogsServiceResponse{}, nil
				}}
				url := c.GRPC
				if protocol != "grpc" {
					url = c.HTTP
				}
				r := testRecorder(t, url(t), protocol)
				r.emit(contextEvent, "c", time.Now(), func() any { return struct{}{} })
				for range 10 {
					r.emit(event, "c", time.Now(), func() any { return struct{}{} })
				}
				go r.run()
				r.close()
				if requests != tt.requests {
					t.Errorf("%d requests, want %d", requests, tt.requests)
				}
				for _, counter := range []struct {
					name      string
					got, want float64
				}{
					{"generated", testutil.ToFloat64(r.health.generated.WithLabelValues(event)), 10},
					{"rejected", testutil.ToFloat64(r.health.dropped.WithLabelValues(event, "export_rejected")), tt.rejected},
					{"failed", testutil.ToFloat64(r.health.dropped.WithLabelValues(event, "export_failed")), tt.failed},
					{"unconfirmed", testutil.ToFloat64(r.health.unconfirmed.WithLabelValues(event)), tt.unconfirmed},
					{"errors", testutil.ToFloat64(r.health.errors), tt.errors},
				} {
					if counter.got != counter.want {
						t.Errorf("%s: %v, want %v", counter.name, counter.got, counter.want)
					}
				}
			})
		}
	}
}

func testRecorder(t *testing.T, url, protocol string) *recorder {
	t.Helper()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", url)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", protocol)
	t.Setenv("OTEL_EXPORTER_OTLP_COMPRESSION", "gzip")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "eth.node.id=node%201")
	r, err := newRecorder("test", []string{eventContext, eventStage}, prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	r.pause = time.Millisecond
	return r
}

// The context goes before what refers to it, and again after the collector was away. Records keep their numbers.
func TestContextIsRepeated(t *testing.T) {
	away := false
	c := &testcollector.Collector{Answer: func(*collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error) {
		if away {
			return nil, errors.New("away")
		}
		return &collector.ExportLogsServiceResponse{}, nil
	}}
	r := testRecorder(t, c.GRPC(t), "grpc")
	emit := func(event string) record {
		r.emit(event, "c", time.Now(), func() any { return struct{}{} })
		return <-r.queue
	}
	r.send([]record{emit(eventStage), emit(eventContext)})
	away = true
	r.send([]record{emit(eventStage)})
	away = false
	r.send([]record{emit(eventStage)})
	var events []any
	var numbers []any
	for _, one := range c.Records("") {
		events, numbers = append(events, one["event_name"]), append(numbers, one["event_seq"])
	}
	want, wantNumbers := []any{eventContext, eventStage, eventContext, eventStage}, []any{int64(1), int64(0), int64(1), int64(3)}
	for i := range want {
		if len(events) != len(want) || events[i] != want[i] || numbers[i] != wantNumbers[i] {
			t.Fatalf("events %v with numbers %v, want %v with %v", events, numbers, want, wantNumbers)
		}
	}
	if got := testutil.ToFloat64(r.health.unconfirmed.WithLabelValues(eventContext)); got != 1 {
		t.Errorf("%v contexts taken, want 1", got)
	}
	r.hangUp()
}

// Nothing waits for a collector that is away: what does not fit in the queue is dropped.
func TestFullQueue(t *testing.T) {
	r := testRecorder(t, "http://127.0.0.1:1", "grpc")
	for range queued + 5 {
		r.emit(eventStage, "c", time.Now(), func() any { return struct{}{} })
	}
	if got := testutil.ToFloat64(r.health.dropped.WithLabelValues(eventStage, "queue_full")); got != 5 {
		t.Errorf("%v records dropped, want 5", got)
	}
	if last := queued + 5; int(r.seq) != last {
		t.Errorf("next number %d, want %d", r.seq, last)
	}
	r.hangUp()
}

func TestInvalidRecord(t *testing.T) {
	c := &testcollector.Collector{}
	r := testRecorder(t, c.GRPC(t), "grpc")
	r.emit(eventStage, "c", time.Now(), func() any { return struct{ Half float64 }{0.5} })
	r.emit(eventStage, "c", time.Now(), func() any { return struct{}{} })
	go r.run()
	r.close()
	dropped := testutil.ToFloat64(r.health.dropped.WithLabelValues(eventStage, "record_invalid"))
	if taken := testutil.ToFloat64(r.health.unconfirmed.WithLabelValues(eventStage)); dropped != 1 || taken != 1 || len(c.Records("")) != 1 {
		t.Errorf("%v records dropped and %v taken, want one of each", dropped, taken)
	}
}

func TestReadSettings(t *testing.T) {
	const logs, all = "OTEL_EXPORTER_OTLP_LOGS_", "OTEL_EXPORTER_OTLP_"
	for _, tt := range []struct {
		name     string
		env      map[string]string
		endpoint string // Or empty for an error.
	}{
		{"nothing", nil, "http://localhost:4317"},
		{"over HTTP", map[string]string{all + "PROTOCOL": "http/protobuf"}, "http://localhost:4318/v1/logs"},
		{"a base URL", map[string]string{all + "PROTOCOL": "http/protobuf", all + "ENDPOINT": "https://c/x"}, "https://c/x/v1/logs"},
		{"a URL for logs", map[string]string{logs + "PROTOCOL": "http/protobuf", all + "PROTOCOL": "grpc", logs + "ENDPOINT": "http://c/x", all + "ENDPOINT": "http://d"}, "http://c/x"},
		{"gRPC", map[string]string{logs + "ENDPOINT": "http://c:1"}, "http://c:1"},
		{"gRPC with a path", map[string]string{logs + "ENDPOINT": "http://c:1/v1/logs"}, ""},
		{"gRPC without a port", map[string]string{logs + "ENDPOINT": "http://c"}, ""},
		{"no scheme", map[string]string{logs + "ENDPOINT": "c:4317"}, ""},
		{"unknown protocol", map[string]string{all + "PROTOCOL": "http/json"}, ""},
		{"unknown compression", map[string]string{all + "COMPRESSION": "zstd"}, ""},
		{"no timeout", map[string]string{all + "TIMEOUT": "0"}, ""},
		{"bad headers", map[string]string{all + "HEADERS": "secret"}, ""},
		{"a certificate without TLS", map[string]string{all + "CERTIFICATE": "x"}, ""},
		{"no such certificate", map[string]string{all + "ENDPOINT": "https://c:1", all + "CERTIFICATE": "/nonexistent"}, ""},
		{"no node", map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "a=b"}, ""},
	} {
		getenv := func(name string) string {
			if value, ok := tt.env[name]; ok || name != "OTEL_RESOURCE_ATTRIBUTES" {
				return value
			}
			return "eth.node.id=node-1,service.instance.id=mine"
		}
		s, err := readSettings(getenv, "gean-bn")
		if (err == nil) != (tt.endpoint != "") || err == nil && s.endpoint.String() != tt.endpoint {
			t.Errorf("%s: %+v, %v, want %q", tt.name, s, err, tt.endpoint)
		}
		if err == nil && (s.resource["service.instance.id"] != "" || s.service != "gean-bn") {
			t.Errorf("%s: resource %v of %s", tt.name, s.resource, s.service)
		}
	}
}
