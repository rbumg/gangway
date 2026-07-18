// Command gangway runs the controller manager and the mutating webhook that
// together provide all-or-nothing admission for gangs of pods.
package main

import (
	"crypto/tls"
	"flag"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	ctrlwebhook "sigs.k8s.io/controller-runtime/pkg/webhook"

	schedulingv1alpha1 "github.com/rbumg/gangway/api/v1alpha1"
	"github.com/rbumg/gangway/internal/controller"
	"github.com/rbumg/gangway/internal/webhook"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(schedulingv1alpha1.AddToScheme(scheme))
}

func main() {
	var (
		metricsAddr          string
		probeAddr            string
		enableLeaderElection bool
		secureMetrics        bool
		enableWebhook        bool
		webhookPort          int
		webhookCertDir       string
		strictCapacity       bool
	)
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the health probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election so only one controller manager is active at a time.")
	flag.BoolVar(&secureMetrics, "metrics-secure", false,
		"Serve the metrics endpoint over HTTPS with authn/authz instead of HTTP.")
	flag.BoolVar(&enableWebhook, "enable-webhook", true,
		"Serve the pod-mutating webhook. Disable only for local runs without certificates; "+
			"without the webhook, member pods are never gated.")
	flag.IntVar(&webhookPort, "webhook-port", 9443, "The port the webhook server binds to.")
	flag.StringVar(&webhookCertDir, "webhook-cert-dir", "",
		"Directory holding tls.crt and tls.key for the webhook server. "+
			"Defaults to controller-runtime's /tmp/k8s-webhook-server/serving-certs.")
	flag.BoolVar(&strictCapacity, "strict-capacity", false,
		"Block admission when the advisory capacity check cannot run. "+
			"By default an erroring check admits permissively.")
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	metricsOpts := server.Options{BindAddress: metricsAddr}
	if secureMetrics {
		metricsOpts.SecureServing = true
		metricsOpts.TLSOpts = []func(*tls.Config){func(c *tls.Config) { c.MinVersion = tls.VersionTLS12 }}
	}

	mgrOpts := ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsOpts,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "gangway.scheduling.rbumg.dev",
	}
	if enableWebhook {
		mgrOpts.WebhookServer = ctrlwebhook.NewServer(ctrlwebhook.Options{
			Port:    webhookPort,
			CertDir: webhookCertDir,
		})
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), mgrOpts)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := (&controller.GangReconciler{
		Client:         mgr.GetClient(),
		Scheme:         mgr.GetScheme(),
		StrictCapacity: strictCapacity,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Gang")
		os.Exit(1)
	}

	if enableWebhook {
		if err := (&webhook.PodGater{}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create webhook", "webhook", "PodGater")
			os.Exit(1)
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	readyz := healthz.Checker(healthz.Ping)
	if enableWebhook {
		readyz = mgr.GetWebhookServer().StartedChecker()
	}
	if err := mgr.AddReadyzCheck("readyz", readyz); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
