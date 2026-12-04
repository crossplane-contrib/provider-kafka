package common

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/crossplane-contrib/provider-kafka/internal/controller/common/commontest"
)

// TestKafkaClientTLSBlocks checks that the Kafka client key reads the broker
// tls block only, so a broken Connect tls block cannot fail Topics, ACLs or Users.
func TestKafkaClientTLSBlocks(t *testing.T) {
	t.Parallel()

	const missing = `{"caCertificateSecretRef":{"name":"missing","namespace":"ns"}}`
	ctx := context.Background()
	kube := clientfake.NewClientBuilder().Build()
	newFn := func(context.Context, []byte, client.Client) (*kadm.Client, error) {
		return &kadm.Client{}, nil
	}

	cache := &commontest.ClientCache{}
	_, release, err := KafkaClient(ctx, cache, kube, []byte(`{"brokers":["b:9092"],"connect":{"url":"http://c","tls":`+missing+`}}`), newFn)
	require.NoError(t, err, "the Connect tls block must not be read")
	release()
	assert.Equal(t, 1, cache.Released)

	_, _, err = KafkaClient(ctx, cache, kube, []byte(`{"brokers":["b:9092"],"tls":`+missing+`}`), newFn)
	require.ErrorContains(t, err, "cannot get secret ns/missing")

	_, _, err = KafkaClient(ctx, cache, kube, []byte(`not json`), newFn)
	require.NoError(t, err, "newFn reports malformed credentials")
}
