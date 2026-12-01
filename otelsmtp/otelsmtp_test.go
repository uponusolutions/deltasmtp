package otelsmtp_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uponusolutions/deltasmtp/client"
	"github.com/uponusolutions/deltasmtp/mailer"
	"github.com/uponusolutions/deltasmtp/otelsmtp"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
)

func TestTelemetry(t *testing.T) {
	for _, chunking := range []bool{true, false} {
		name := "DATA"
		if chunking {
			name = "BDAT"
		}
		t.Run(name, func(t *testing.T) {
			r := newRecorder(t)
			srv, addr := startServer(t, r.tel)

			report, err := mailer.Send(t.Context(), "alice@example.com",
				[]string{"bob@example.com", "bad@example.com"}, large,
				mailer.WithServerAddresses(addr), mailer.WithSecurity(mailer.SecurityPlain),
				mailer.WithBasic(client.WithEnableCHUNKING(chunking)), mailer.WithObserver(r.tel))
			require.NoError(t, err)
			require.Len(t, report.Failures, 1)
			require.NoError(t, srv.Shutdown(t.Context())) // waits for ConnEnd

			// client side
			send := r.span(t, "smtp.send")
			assert.Equal(t, codes.Unset, send.Status().Code)
			assert.Equal(t, trace.SpanKindClient, send.SpanKind())
			assert.Equal(t, int64(2), attr(send.Attributes(), otelsmtp.RecipientCountKey).AsInt64())
			assert.Equal(t, int64(1), attr(send.Attributes(), otelsmtp.AcceptedCountKey).AsInt64())
			assert.Equal(t, int64(1), attr(send.Attributes(), otelsmtp.PermanentCountKey).AsInt64())
			assert.Equal(t, "127.0.0.1", attr(send.Attributes(), "server.address").AsString())
			assert.Equal(t, "plain", attr(send.Attributes(), otelsmtp.TLSOutcomeKey).AsString())
			require.Len(t, send.Events(), 1)
			transfer := send.Events()[0]
			assert.Equal(t, "smtp.transfer", transfer.Name)
			assert.Equal(t, int64(len(large)), attr(transfer.Attributes, otelsmtp.MessageSizeKey).AsInt64())
			assert.Positive(t, attr(transfer.Attributes, otelsmtp.TransferRateKey).AsFloat64())

			dial := r.span(t, "smtp.dial")
			assert.Equal(t, trace.SpanKindInternal, dial.SpanKind(), "send is the client span")
			assert.Equal(t, send.SpanContext().SpanID(), dial.Parent().SpanID(), "dial is a child of send")
			assert.Equal(t, "127.0.0.1", attr(dial.Attributes(), "server.address").AsString())
			assert.False(t, attr(dial.Attributes(), otelsmtp.TLSKey).AsBool())

			// server side
			session := r.span(t, "smtp.session")
			assert.Equal(t, trace.SpanKindServer, session.SpanKind())
			assert.Equal(t, codes.Unset, session.Status().Code, "QUIT is a regular end")
			assert.Equal(t, "localhost", attr(session.Attributes(), otelsmtp.HeloKey).AsString())
			assert.Equal(t, "127.0.0.1", attr(session.Attributes(), "network.peer.address").AsString())
			require.Len(t, session.Events(), 1)
			assert.Equal(t, "smtp.rejection", session.Events()[0].Name)
			assert.Equal(t, "RCPT", attr(session.Events()[0].Attributes, otelsmtp.CommandKey).AsString())

			message := r.span(t, "smtp.message")
			assert.Equal(t, session.SpanContext().SpanID(), message.Parent().SpanID(), "message is a child of session")
			assert.Equal(t, int64(len(large)), attr(message.Attributes(), otelsmtp.MessageSizeKey).AsInt64())
			assert.Equal(t, int64(1), attr(message.Attributes(), otelsmtp.RecipientCountKey).AsInt64())
			assert.Positive(t, attr(message.Attributes(), otelsmtp.TransferRateKey).AsFloat64())

			// metrics
			recipients := metricData[metricdata.Sum[int64]](t, r, "smtp.client.recipients")
			byOutcome := map[string]int64{}
			for _, dp := range recipients.DataPoints {
				v, _ := dp.Attributes.Value(otelsmtp.RecipientOutcomeKey)
				code, _ := dp.Attributes.Value(otelsmtp.ReplyCodeKey)
				byOutcome[fmt.Sprint(v.AsString(), " ", code.AsInt64())] = dp.Value
			}
			assert.Equal(t, map[string]int64{"accepted 0": 1, "permanent 550": 1}, byOutcome)

			conns := metricData[metricdata.Sum[int64]](t, r, "smtp.client.connections")
			require.Len(t, conns.DataPoints, 1)
			outcome, _ := conns.DataPoints[0].Attributes.Value(otelsmtp.TLSOutcomeKey)
			assert.Equal(t, "plain", outcome.AsString())
			assert.Equal(t, int64(1), conns.DataPoints[0].Value)

			clientSize := metricData[metricdata.Histogram[int64]](t, r, "smtp.client.message.size")
			require.Len(t, clientSize.DataPoints, 1)
			assert.Equal(t, int64(len(large)), clientSize.DataPoints[0].Sum)

			rcpts := metricData[metricdata.Histogram[int64]](t, r, "smtp.server.message.recipients")
			require.Len(t, rcpts.DataPoints, 1)
			assert.Equal(t, int64(1), rcpts.DataPoints[0].Sum)

			rejections := metricData[metricdata.Sum[int64]](t, r, "smtp.server.rejections")
			require.Len(t, rejections.DataPoints, 1)
			assert.Equal(t, int64(1), rejections.DataPoints[0].Value)
			code, _ := rejections.DataPoints[0].Attributes.Value(otelsmtp.ReplyCodeKey)
			assert.Equal(t, int64(550), code.AsInt64())

			size := metricData[metricdata.Histogram[int64]](t, r, "smtp.server.message.size")
			require.Len(t, size.DataPoints, 1)
			assert.Equal(t, int64(len(large)), size.DataPoints[0].Sum)

			for _, name := range []string{"smtp.server.active_connections", "smtp.client.active_connections"} {
				active := metricData[metricdata.Sum[int64]](t, r, name)
				require.Len(t, active.DataPoints, 1, name)
				assert.Equal(t, int64(0), active.DataPoints[0].Value, name)
			}

			for _, name := range []string{
				"smtp.server.connection.duration", "smtp.server.message.duration",
				"smtp.server.message.transfer.duration", "smtp.server.message.transfer.rate",
				"smtp.client.dial.duration", "smtp.client.send.duration",
				"smtp.client.message.transfer.duration", "smtp.client.message.reply.duration",
				"smtp.client.message.transfer.rate", "smtp.client.connection.duration",
			} {
				h := metricData[metricdata.Histogram[float64]](t, r, name)
				require.Len(t, h.DataPoints, 1, name)
				assert.Equal(t, uint64(1), h.DataPoints[0].Count, name)
			}
		})
	}
}

func TestForeignContext(t *testing.T) {
	r := newRecorder(t)
	r.tel.ConnEnd(t.Context(), nil, nil)
	r.tel.MessageEnd(t.Context(), nil, 0, 0, nil)
	r.tel.DialEnd(t.Context(), nil, nil)
	r.tel.SendEnd(t.Context(), nil, mailer.Report{}, nil)
	assert.Empty(t, r.spans.Ended())
}

func TestNewDefaults(t *testing.T) {
	tel, err := otelsmtp.New(otelsmtp.WithTracerProvider(nil), otelsmtp.WithMeterProvider(nil))
	require.NoError(t, err)
	require.NotNil(t, tel)
}
