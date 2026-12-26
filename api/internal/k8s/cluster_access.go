package k8s

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// ErrClusterAccessDisabled means the chart was not told to turn cluster access on.
var ErrClusterAccessDisabled = errors.New("cluster access is not enabled")

const clusterTokenTTL = time.Hour

// ClusterAccess hands out clients for the separate, cluster-wide identity.
//
// Vesta's own identity stays narrow. The wide one is a ServiceAccount the chart creates only
// when clusterAccess.enabled is set, and it is used only by the cluster pages, through
// short-lived tokens that are never written down.
type ClusterAccess struct {
	base      *rest.Config
	clientset kubernetes.Interface

	// ServiceAccount is the cluster-wide identity, empty when cluster access is off.
	ServiceAccount string
	Namespace      string
	// OwnCredentials browses with the API's own kubeconfig. For development only: inside a
	// cluster it is ignored, so it cannot stand in for the chart setting.
	OwnCredentials bool

	mu      sync.Mutex
	current *Client
	renewAt time.Time
}

func NewClusterAccess(c *Client, namespace string) *ClusterAccess {
	return &ClusterAccess{
		base: c.Config, clientset: c.Clientset, Namespace: namespace,
		ServiceAccount: strings.TrimSpace(os.Getenv("VESTA_CLUSTER_ACCESS_SERVICE_ACCOUNT")),
		OwnCredentials: os.Getenv("VESTA_CLUSTER_ACCESS_OWN_CREDENTIALS") == "true" && os.Getenv("KUBERNETES_SERVICE_HOST") == "",
	}
}

func (a *ClusterAccess) Enabled() bool {
	return a != nil && (a.ServiceAccount != "" || a.OwnCredentials)
}

// Client returns a client acting as the cluster-wide identity.
func (a *ClusterAccess) Client(ctx context.Context) (*Client, error) {
	if !a.Enabled() {
		return nil, ErrClusterAccessDisabled
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current != nil && time.Now().Before(a.renewAt) {
		return a.current, nil
	}

	if a.OwnCredentials {
		client, err := clientFor(rest.CopyConfig(a.base))
		if err != nil {
			return nil, err
		}
		a.current, a.renewAt = client, time.Now().Add(clusterTokenTTL)
		return client, nil
	}

	ttl := int64(clusterTokenTTL.Seconds())
	token, err := a.clientset.CoreV1().ServiceAccounts(a.Namespace).CreateToken(ctx, a.ServiceAccount,
		&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &ttl}}, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("getting a token for %s: %w", a.ServiceAccount, err)
	}

	// Anonymous first: copying the config would carry the API's own credentials along.
	config := rest.AnonymousClientConfig(a.base)
	config.BearerToken = token.Status.Token
	client, err := clientFor(config)
	if err != nil {
		return nil, err
	}
	// The server may grant less than was asked for. Renew at three quarters of what it gave.
	life := time.Until(token.Status.ExpirationTimestamp.Time)
	a.current, a.renewAt = client, time.Now().Add(life*3/4)
	return client, nil
}

func clientFor(config *rest.Config) (*Client, error) {
	dyn, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	cs, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return &Client{Dynamic: dyn, Clientset: cs, Config: config}, nil
}
