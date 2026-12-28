/*
Copyright 2026 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/alecthomas/kong"
	changelogsv1alpha1 "github.com/crossplane/crossplane-runtime/v2/apis/changelogs/proto/v1alpha1"
	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/gate"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/customresourcesgate"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	runtimescheme "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	clusterapis "github.com/crossplane-contrib/provider-kafka/apis/cluster"
	aclv1alpha1cluster "github.com/crossplane-contrib/provider-kafka/apis/cluster/acl/v1alpha1"
	topicv1alpha1cluster "github.com/crossplane-contrib/provider-kafka/apis/cluster/topic/v1alpha1"
	userv1alpha1cluster "github.com/crossplane-contrib/provider-kafka/apis/cluster/user/v1alpha1"
	kafkav1alpha1cluster "github.com/crossplane-contrib/provider-kafka/apis/cluster/v1alpha1"
	namespacedapis "github.com/crossplane-contrib/provider-kafka/apis/namespaced"
	aclv1alpha1namespaced "github.com/crossplane-contrib/provider-kafka/apis/namespaced/acl/v1alpha1"
	topicv1alpha1namespaced "github.com/crossplane-contrib/provider-kafka/apis/namespaced/topic/v1alpha1"
	userv1alpha1namespaced "github.com/crossplane-contrib/provider-kafka/apis/namespaced/user/v1alpha1"
	kafkav1alpha1namespaced "github.com/crossplane-contrib/provider-kafka/apis/namespaced/v1alpha1"
	"github.com/crossplane-contrib/provider-kafka/internal/clients/kafka"
	clustercontroller "github.com/crossplane-contrib/provider-kafka/internal/controller/cluster"
	namespacedcontroller "github.com/crossplane-contrib/provider-kafka/internal/controller/namespaced"
	"github.com/crossplane-contrib/provider-kafka/internal/version"
)

type flags struct {
	Debug          bool `help:"Run with debug logging." short:"d"`
	LeaderElection bool `help:"Use leader election for the controller manager." short:"l" default:"false" env:"LEADER_ELECTION"`

	SyncPeriod              time.Duration `help:"Controller manager sync period such as 300ms, 1.5h, or 2h45m" short:"s" default:"1h"`
	PollInterval            time.Duration `help:"How often individual resources will be checked for drift from the desired state" default:"1m"`
	PollStateMetricInterval time.Duration `help:"State metric recording interval" default:"5s"`

	MaxReconcileRate         int    `help:"The global maximum number of reconciles per second across all controllers, with bursts of up to 10 times this rate." default:"10"`
	MaxConcurrentReconciles  int    `help:"The maximum number of resources each controller reconciles at the same time." default:"10"`
	EnableManagementPolicies bool   `help:"Enable support for Management Policies." default:"true" env:"ENABLE_MANAGEMENT_POLICIES"`
	EnableChangeLogs         bool   `help:"Enable support for capturing change logs during reconciliation." default:"false" env:"ENABLE_CHANGE_LOGS"`
	ChangelogsSocketPath     string `help:"Path for changelogs socket (if enabled)" default:"/var/run/changelogs/changelogs.sock" env:"CHANGELOGS_SOCKET_PATH"`

	BrokerConnectionTimeout time.Duration `help:"Timeout for establishing connection to Kafka brokers. tls.dialTimeoutSeconds in the provider secret overrides it." default:"10s"`
	ClientIdleTimeout       time.Duration `help:"How long a cached Kafka or Kafka Connect client may stay unused before it is closed." default:"10m" env:"CLIENT_IDLE_TIMEOUT"`
	EnableSecretCache       bool          `help:"Enable caching of Secret objects. When true, Secrets are served from the informer cache instead of direct API calls. This reduces API server load but increases memory usage." default:"true" env:"ENABLE_SECRET_CACHE"`
}

// Validate is called by kong after parsing.
func (f flags) Validate() error {
	switch {
	case f.MaxReconcileRate <= 0:
		return fmt.Errorf("--max-reconcile-rate must be positive, got %d", f.MaxReconcileRate)
	case f.MaxConcurrentReconciles <= 0:
		return fmt.Errorf("--max-concurrent-reconciles must be positive, got %d", f.MaxConcurrentReconciles)
	case f.ClientIdleTimeout <= 0:
		return fmt.Errorf("--client-idle-timeout must be positive, got %s", f.ClientIdleTimeout)
	case f.BrokerConnectionTimeout <= 0:
		return fmt.Errorf("--broker-connection-timeout must be positive, got %s", f.BrokerConnectionTimeout)
	}
	return nil
}

var cli flags

func main() {
	ctx := kong.Parse(&cli, kong.Description("Crossplane Kafka Provider"))

	zl := zap.New(zap.UseDevMode(cli.Debug))
	log := logging.NewLogrLogger(zl.WithName("provider-kafka"))
	if cli.Debug {
		// The controller-runtime runs with a no-op logger by default. It is
		// *very* verbose even at info level, so we only provide it a real
		// logger when we're running in debug mode.
		ctrl.SetLogger(zl)
		kafka.LogLevel = kgo.LogLevelDebug
	} else {
		// Setting the controller-runtime logger to a no-op logger by default. This
		// is not really needed, but otherwise we get a warning from the
		// controller-runtime.
		ctrl.SetLogger(zap.New(zap.WriteTo(io.Discard)))
	}
	ctx.Bind(log)

	kafka.ClientIdleTimeout = cli.ClientIdleTimeout
	kafka.BrokerConnectionTimeout = cli.BrokerConnectionTimeout

	cfg, err := ctrl.GetConfig()
	ctx.FatalIfErrorf(err, "Cannot get API server rest config")

	var clientOpts client.Options
	if !cli.EnableSecretCache {
		clientOpts = client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{&corev1.Secret{}},
			},
		}
	}

	scheme := runtimescheme.NewScheme()
	ctx.FatalIfErrorf(clientgoscheme.AddToScheme(scheme), "Cannot add client-go scheme")
	ctx.FatalIfErrorf(clusterapis.AddToScheme(scheme), "Cannot add Cluster Kafka APIs to scheme")
	ctx.FatalIfErrorf(namespacedapis.AddToScheme(scheme), "Cannot add Namespaced Kafka APIs to scheme")
	ctx.FatalIfErrorf(apiextensionsv1.AddToScheme(scheme), "Cannot add CustomResourceDefinition to scheme")

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                     scheme,
		Client:                     clientOpts,
		LeaderElection:             cli.LeaderElection,
		LeaderElectionID:           "crossplane-leader-election-provider-kafka",
		LeaderElectionResourceLock: resourcelock.LeasesResourceLock,
		LeaseDuration:              func() *time.Duration { d := 60 * time.Second; return &d }(),
		RenewDeadline:              func() *time.Duration { d := 50 * time.Second; return &d }(),
		Cache: cache.Options{
			SyncPeriod:       &cli.SyncPeriod,
			DefaultTransform: cache.TransformStripManagedFields(),
			ByObject: map[client.Object]cache.ByObject{
				&apiextensionsv1.CustomResourceDefinition{}: {
					Transform: customresourcesgate.TransformStripCRDSchema,
				},
			},
		},
	})
	ctx.FatalIfErrorf(err, "Cannot create controller manager")

	metricRecorder := managed.NewMRMetricRecorder()
	stateMetrics := statemetrics.NewMRStateMetrics()

	metrics.Registry.MustRegister(metricRecorder)
	metrics.Registry.MustRegister(stateMetrics)

	o := controller.Options{
		Logger:                  log,
		MaxConcurrentReconciles: cli.MaxConcurrentReconciles,
		PollInterval:            cli.PollInterval,
		GlobalRateLimiter:       ratelimiter.NewGlobal(cli.MaxReconcileRate),
		Features:                &feature.Flags{},
		MetricOptions: &controller.MetricOptions{
			PollStateMetricInterval: cli.PollStateMetricInterval,
			MRMetrics:               metricRecorder,
			MRStateMetrics:          stateMetrics,
		},
		// Every group with a gated controller, including ProviderConfig groups,
		// or the CRD gate never opens for it.
		Groups: []string{
			kafkav1alpha1cluster.Group,
			kafkav1alpha1namespaced.Group,
			topicv1alpha1cluster.Group,
			aclv1alpha1cluster.Group,
			userv1alpha1cluster.Group,
			topicv1alpha1namespaced.Group,
			aclv1alpha1namespaced.Group,
			userv1alpha1namespaced.Group,
		},
	}

	if cli.EnableManagementPolicies {
		o.Features.Enable(feature.EnableBetaManagementPolicies)
		log.Info("Beta feature enabled", "flag", feature.EnableBetaManagementPolicies)
	}

	if cli.EnableChangeLogs {
		o.Features.Enable(feature.EnableAlphaChangeLogs)
		log.Info("Alpha feature enabled", "flag", feature.EnableAlphaChangeLogs)

		conn, err := grpc.NewClient("unix://"+cli.ChangelogsSocketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
		ctx.FatalIfErrorf(err, "failed to create change logs client connection at %s", cli.ChangelogsSocketPath)

		clo := controller.ChangeLogOptions{
			ChangeLogger: managed.NewGRPCChangeLogger(
				changelogsv1alpha1.NewChangeLogServiceClient(conn),
				managed.WithProviderVersion(fmt.Sprintf("provider-kafka:%s", version.Version))),
		}
		o.ChangeLogOptions = &clo
	}

	canSafeStart, err := canWatchCRD(context.Background(), mgr)

	ctx.FatalIfErrorf(err, "SafeStart precheck failed")

	if canSafeStart {
		o.Gate = new(gate.Gate[schema.GroupVersionKind])
		ctx.FatalIfErrorf(clustercontroller.SetupGated(mgr, o), "Cannot setup Cluster Kafka controllers")
		ctx.FatalIfErrorf(namespacedcontroller.SetupGated(mgr, o), "Cannot setup Namespaced Kafka controllers")
		ctx.FatalIfErrorf(customresourcesgate.Setup(mgr, o), "Cannot setup CRD gate controller")
	} else {
		log.Info("Provider has missing RBAC permissions for watching CRDs, controller SafeStart capability will be disabled")
		ctx.FatalIfErrorf(clustercontroller.Setup(mgr, o), "Cannot setup Cluster Kafka controllers")
		ctx.FatalIfErrorf(namespacedcontroller.Setup(mgr, o), "Cannot setup Namespaced Kafka controllers")
	}

	ctx.FatalIfErrorf(mgr.Start(ctrl.SetupSignalHandler()), "Cannot start controller manager")
}

func canWatchCRD(ctx context.Context, mgr manager.Manager) (bool, error) {
	if err := authv1.AddToScheme(mgr.GetScheme()); err != nil {
		return false, err
	}
	verbs := []string{"get", "list", "watch"}
	for _, verb := range verbs {
		sar := &authv1.SelfSubjectAccessReview{
			Spec: authv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: &authv1.ResourceAttributes{
					Group:    "apiextensions.k8s.io",
					Resource: "customresourcedefinitions",
					Verb:     verb,
				},
			},
		}
		if err := mgr.GetClient().Create(ctx, sar); err != nil {
			return false, errors.Wrapf(err, "unable to perform RBAC check for verb %s on CustomResourceDefinitions", verb)
		}
		if !sar.Status.Allowed {
			return false, nil
		}
	}
	return true, nil
}
