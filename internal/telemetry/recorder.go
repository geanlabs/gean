// Package telemetry sends measurements of what the node does, and when, to an OpenTelemetry collector. The events
// are those that clients share, so that their timing can be compared.
//
// https://github.com/ethDreamer/pq-measurement-spec
package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	collector "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	logs "go.opentelemetry.io/proto/otlp/logs/v1"
	resource "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/geanlabs/gean/internal/core/logger"
)

const (
	schemaVersion = "eth.telemetry/0.6"
	// queued is how many records may wait for the collector. More are dropped.
	queued = 8192
	// batch is the most records of a request.
	batch = 512
	tries = 3
	// drainTime is how long Close waits for the last records to be sent.
	drainTime = 5 * time.Second
)

// record is of one event.
type record struct {
	event   string
	context string
	seq     uint64
	at      time.Time
	// data returns the event's own fields, as a struct with JSON names. It is called on the sender's goroutine.
	data func() any
}

// failing is data that may be of an operation that failed.
type failing interface {
	// failure returns why it failed, or nothing.
	failure() string
}

// recorder numbers records and sends them on. No method waits for the collector.
type recorder struct {
	settings *settings
	// process identifies this run of the program.
	process string
	started time.Time
	health  *health
	call    call
	hangUp  func()
	// pause is before the second try of a request. The next one is longer.
	pause time.Duration
	// tick is how often records are sent.
	tick time.Duration

	// mu keeps records in the order of their numbers.
	mu     sync.Mutex
	seq    uint64
	closed bool
	queue  chan record
	// onTick is called now and then on the sender's goroutine.
	onTick func()

	// contexts are the records that others refer to. The collector has those before told, and once had those
	// before counted.
	contexts      []record
	told, counted int
	// away is set while the collector does not answer.
	away    bool
	ctx     context.Context
	cancel  context.CancelFunc
	stopped chan struct{}
}

func newRecorder(service string, events []string, registry prometheus.Registerer) (*recorder, error) {
	s, err := readSettings(os.Getenv, service)
	if err != nil {
		return nil, err
	}
	r := &recorder{
		settings: s, process: uuid.NewString(), started: time.Now(), health: newHealth(events),
		queue: make(chan record, queued), stopped: make(chan struct{}), onTick: func() {},
		pause: time.Second, tick: time.Second,
	}
	if err := r.health.register(registry); err != nil {
		return nil, err
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	r.call, r.hangUp, err = dial(s)
	return r, err
}

// emit takes a record.
func (r *recorder) emit(event, contextID string, at time.Time, data func() any) {
	r.health.generated.WithLabelValues(event).Inc()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		r.health.dropped.WithLabelValues(event, "shutdown").Inc()
		return
	}
	seq := r.seq
	// A record that is dropped leaves a gap.
	r.seq++
	select {
	case r.queue <- record{event, contextID, seq, at, data}:
	default:
		r.health.dropped.WithLabelValues(event, "queue_full").Inc()
	}
}

// run sends records until close is called.
func (r *recorder) run() {
	defer close(r.stopped)
	defer r.hangUp()
	defer r.cancel()
	ticker := time.NewTicker(r.tick)
	defer ticker.Stop()
	var waiting []record
	for {
		select {
		case one, ok := <-r.queue:
			if !ok {
				r.send(waiting)
				for _, one := range r.contexts[r.counted:] {
					r.health.dropped.WithLabelValues(one.event, "shutdown").Inc()
				}
				return
			}
			if waiting = append(waiting, one); len(waiting) < batch {
				continue
			}
		case <-ticker.C:
			r.onTick()
		}
		r.send(waiting)
		waiting = waiting[:0]
	}
}

// close sends what is left, if that does not take too long.
func (r *recorder) close() {
	r.mu.Lock()
	r.closed = true
	close(r.queue)
	r.mu.Unlock()
	timer := time.AfterFunc(drainTime, r.cancel)
	defer timer.Stop()
	<-r.stopped
}

// send makes a request for the records of each event, so that it is known of which event the collector refuses some.
func (r *recorder) send(records []record) {
	byEvent := map[string][]record{}
	var order []string
	for _, one := range records {
		if strings.HasSuffix(one.event, ".context") {
			r.contexts = append(r.contexts, one)
			continue
		}
		if byEvent[one.event] == nil {
			order = append(order, one.event)
		}
		byEvent[one.event] = append(byEvent[one.event], one)
	}
	for ; r.told < len(r.contexts); r.told++ {
		if !r.export(r.contexts[r.told:r.told+1], r.told < r.counted) {
			for _, event := range order {
				r.health.dropped.WithLabelValues(event, "export_failed").Add(float64(len(byEvent[event])))
			}
			return
		}
		r.counted = max(r.counted, r.told+1)
	}
	for _, event := range order {
		if one := byEvent[event]; !r.export(one, false) {
			r.health.dropped.WithLabelValues(event, "export_failed").Add(float64(len(one)))
			// The collector may be another one when it is back.
			r.told = 0
		}
	}
}

// export sends records of one event and reports whether the collector answered. Its answer is not counted if it had
// the records before.
func (r *recorder) export(records []record, again bool) bool {
	event := records[0].event
	request := &collector.ExportLogsServiceRequest{ResourceLogs: []*logs.ResourceLogs{{
		Resource:  r.resource(),
		ScopeLogs: []*logs.ScopeLogs{{Scope: &common.InstrumentationScope{Name: "github.com/geanlabs/gean/internal/telemetry"}}},
	}}}
	scope := request.ResourceLogs[0].ScopeLogs[0]
	for i := range records {
		encoded, err := r.encode(&records[i])
		if err != nil {
			// The data is made here, so this is a bug.
			logger.Error(logger.Node, "telemetry record %s: %v", event, err)
			r.health.dropped.WithLabelValues(event, "record_invalid").Inc()
			continue
		}
		scope.LogRecords = append(scope.LogRecords, encoded)
	}
	if len(scope.LogRecords) == 0 {
		return true
	}
	response, err := r.try(request)
	if (err != nil) != r.away {
		if r.away = err != nil; r.away {
			logger.Warn(logger.Node, "telemetry is being lost: %v", err)
		} else {
			logger.Info(logger.Node, "the telemetry collector answers again")
		}
	}
	if err != nil {
		return false
	}
	if again {
		return true
	}
	count, refused := int64(len(scope.LogRecords)), response.GetPartialSuccess().GetRejectedLogRecords()
	if refused > 0 {
		r.health.dropped.WithLabelValues(event, "export_rejected").Add(float64(refused))
	}
	r.health.unconfirmed.WithLabelValues(event).Add(float64(count - refused))
	return true
}

func (r *recorder) try(request *collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error) {
	count := int64(len(request.ResourceLogs[0].ScopeLogs[0].LogRecords))
	for attempt := 1; ; attempt++ {
		response, err := r.call(r.ctx, request)
		if refused := response.GetPartialSuccess().GetRejectedLogRecords(); err == nil && (refused < 0 || refused > count) {
			err = fmt.Errorf("the collector refused %d of %d records", refused, count)
		}
		if err == nil {
			return response, nil
		}
		r.health.errors.Inc()
		if attempt == tries || !errors.Is(err, errRetry) {
			return nil, err
		}
		select {
		case <-time.After(time.Duration(attempt) * r.pause):
		case <-r.ctx.Done():
			return nil, r.ctx.Err()
		}
	}
}

func (r *recorder) resource() *resource.Resource {
	attributes := []*common.KeyValue{text("service.name", r.settings.service), text("service.instance.id", r.process)}
	for name, value := range r.settings.resource {
		attributes = append(attributes, text(name, value))
	}
	return &resource.Resource{Attributes: attributes}
}

// encode returns a record as the collector takes it: each field of the data is an attribute, under the prefix of the
// event's family.
func (r *recorder) encode(one *record) (*logs.LogRecord, error) {
	data := one.data()
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil {
		return nil, err
	}
	out := &logs.LogRecord{
		EventName: one.event, TimeUnixNano: unixNano(one.at), ObservedTimeUnixNano: unixNano(time.Now()),
		SeverityNumber: logs.SeverityNumber_SEVERITY_NUMBER_INFO,
		Attributes: []*common.KeyValue{
			text("eth.telemetry.schema_version", schemaVersion),
			{Key: "eth.telemetry.event_seq", Value: integer(int64(one.seq))}, //nolint:gosec // It counts from zero.
			text("eth.telemetry.context_id", one.context),
			text("eth.telemetry.mode", "production"),
		},
	}
	if f, ok := data.(failing); ok && f.failure() != "" {
		out.SeverityNumber = logs.SeverityNumber_SEVERITY_NUMBER_ERROR
		out.Attributes = append(out.Attributes, text("error.type", f.failure()))
	}
	prefix := one.event[:strings.LastIndexByte(one.event, '.')+1]
	for name, field := range fields {
		value, err := anyValue(field)
		if err != nil {
			return nil, err
		}
		out.Attributes = append(out.Attributes, &common.KeyValue{Key: prefix + name, Value: value})
	}
	return out, nil
}

func unixNano(t time.Time) uint64 { return uint64(t.UnixNano()) } //nolint:gosec // It is after 1970.

func text(name, value string) *common.KeyValue {
	return &common.KeyValue{Key: name, Value: &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: value}}}
}

func integer(value int64) *common.AnyValue {
	return &common.AnyValue{Value: &common.AnyValue_IntValue{IntValue: value}}
}

// anyValue converts what decoding JSON gives.
func anyValue(value any) (*common.AnyValue, error) {
	switch v := value.(type) {
	case string:
		return &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: v}}, nil
	case bool:
		return &common.AnyValue{Value: &common.AnyValue_BoolValue{BoolValue: v}}, nil
	case json.Number:
		number, err := v.Int64()
		return integer(number), err
	case []any:
		list := &common.ArrayValue{}
		for _, item := range v {
			one, err := anyValue(item)
			if err != nil {
				return nil, err
			}
			list.Values = append(list.Values, one)
		}
		return &common.AnyValue{Value: &common.AnyValue_ArrayValue{ArrayValue: list}}, nil
	case map[string]any:
		list := &common.KeyValueList{}
		for name, item := range v {
			one, err := anyValue(item)
			if err != nil {
				return nil, err
			}
			list.Values = append(list.Values, &common.KeyValue{Key: name, Value: one})
		}
		return &common.AnyValue{Value: &common.AnyValue_KvlistValue{KvlistValue: list}}, nil
	}
	return nil, fmt.Errorf("a value of %T", value)
}

// health counts what became of the records.
//
// https://github.com/ethDreamer/pq-measurement-spec/blob/main/spec/exporter-health.md
type health struct {
	generated, dropped, unconfirmed, losses, evictions *prometheus.CounterVec
	// errors counts failed requests, each attempt on its own.
	errors prometheus.Counter
}

func newHealth(events []string) *health {
	vec := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: "pq_measurement_" + name, Help: help}, labels)
	}
	h := &health{
		generated:   vec("generated_total", "Telemetry records made.", "event"),
		dropped:     vec("dropped_total", "Telemetry records given up.", "event", "reason"),
		unconfirmed: vec("export_unconfirmed_total", "Telemetry records that the collector took, and may not have stored yet.", "event"),
		losses:      vec("observation_losses_total", "Observations that never became a record.", "event", "reason"),
		evictions:   vec("summary_evictions_total", "Entries dropped to make room, that later records could have referred to.", "event"),
		errors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "pq_measurement_export_errors_total", Help: "Requests to the collector that failed, counting each try.",
		}),
	}
	for _, event := range events {
		h.generated.WithLabelValues(event)
		h.unconfirmed.WithLabelValues(event)
		h.evictions.WithLabelValues(event)
		h.losses.WithLabelValues(event, "capacity")
		for _, reason := range []string{"queue_full", "record_invalid", "export_failed", "export_rejected", "shutdown"} {
			h.dropped.WithLabelValues(event, reason)
		}
	}
	return h
}

func (h *health) register(registry prometheus.Registerer) error {
	var errs []error
	for _, metric := range []prometheus.Collector{h.generated, h.dropped, h.unconfirmed, h.losses, h.evictions, h.errors} {
		errs = append(errs, registry.Register(metric))
	}
	return errors.Join(errs...)
}
