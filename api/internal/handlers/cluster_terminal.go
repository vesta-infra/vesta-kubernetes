package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
)

const (
	clusterTerminalLabel = "kubernetes.getvesta.sh/cluster-terminal"
	clusterTerminalUser  = "kubernetes.getvesta.sh/user"
	// The longest a terminal can live, whatever happens to the browser or to Vesta.
	clusterTerminalLife  = 4 * time.Hour
	clusterTerminalStart = 2 * time.Minute
)

// The pod ends by itself when nobody connects or the shell is gone, so an idle one does not
// keep its rights if Vesta is not there to remove it. The shell leaves its process id behind.
const (
	terminalKeeper = `sleep 120; while [ -s /tmp/.vesta-shell ] && [ -d "/proc/$(cat /tmp/.vesta-shell)" ]; do sleep 15; done`
	terminalShell  = `echo $$ > /tmp/.vesta-shell; cd; export TERM=xterm-256color; command -v bash >/dev/null && exec bash || exec sh`
)

func releaseName() string {
	if v := strings.TrimSpace(os.Getenv("VESTA_RELEASE_NAME")); v != "" {
		return v
	}
	return "vesta"
}

func clusterTerminalImage() string {
	if v := strings.TrimSpace(os.Getenv("VESTA_CLUSTER_TERMINAL_IMAGE")); v != "" {
		return v
	}
	return "alpine/k8s:1.33.4"
}

func terminalPod(serviceAccount, userID string) *corev1.Pod {
	life, grace, user := int64(clusterTerminalLife.Seconds()), int64(0), int64(1000)
	yes, no := true, false
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "vesta-terminal-",
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "vesta", clusterTerminalLabel: "true", clusterTerminalUser: userID,
			},
		},
		Spec: corev1.PodSpec{
			ServiceAccountName:            serviceAccount,
			RestartPolicy:                 corev1.RestartPolicyNever,
			ActiveDeadlineSeconds:         &life,
			TerminationGracePeriodSeconds: &grace,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: &yes, RunAsUser: &user, RunAsGroup: &user,
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name: "terminal", Image: clusterTerminalImage(),
				Command: []string{"/bin/sh", "-c", terminalKeeper},
				Env:     []corev1.EnvVar{{Name: "HOME", Value: "/tmp"}},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: &no,
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
			}},
		},
	}
}

// CreateClusterTerminal starts a pod holding kubectl. It runs as the cluster-wide identity,
// so opening one takes the same proof as any other change.
func (h *Handler) CreateClusterTerminal(c *gin.Context) {
	if !h.requireClusterUnlock(c) {
		return
	}
	if h.Cluster.ServiceAccount == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{Code: 400, Message: "the terminal needs the service account that the Helm chart creates"})
		return
	}
	ctx := c.Request.Context()
	client, err := h.Cluster.Client(ctx)
	if err != nil {
		clusterFail(c, err)
		return
	}
	pods := client.Clientset.CoreV1().Pods(h.Cluster.Namespace)

	// Pods that outlived their terminal, because Vesta restarted under them.
	if old, err := pods.List(ctx, metav1.ListOptions{LabelSelector: clusterTerminalLabel + "=true"}); err == nil {
		for _, p := range old.Items {
			if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
				_ = pods.Delete(ctx, p.Name, metav1.DeleteOptions{})
			}
		}
	}

	pod, err := pods.Create(ctx, terminalPod(h.Cluster.ServiceAccount, c.GetString("userId")), metav1.CreateOptions{})
	if err != nil {
		clusterFail(c, err)
		return
	}
	h.auditLog(c, "cluster_terminal_open", "cluster", "", pod.Name, "", "", nil)
	c.JSON(http.StatusCreated, gin.H{"pod": pod.Name})
}

// ClusterTerminalWS connects to a terminal this user opened, and removes it afterwards.
//
// No unlock here: a browser cannot send headers on a WebSocket, and only the person who
// unlocked and created the pod can connect to it.
func (h *Handler) ClusterTerminalWS(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), clusterTerminalLife)
	defer cancel()
	client, err := h.Cluster.Client(ctx)
	if err != nil {
		clusterFail(c, err)
		return
	}
	name := c.Query("pod")
	pod, err := client.Clientset.CoreV1().Pods(h.Cluster.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil || pod.Labels[clusterTerminalLabel] != "true" || pod.Labels[clusterTerminalUser] != c.GetString("userId") {
		c.JSON(http.StatusNotFound, models.ErrorResponse{Code: 404, Message: "terminal not found"})
		return
	}
	defer h.removeTerminal(name)
	conn, err := wsUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	stream := newClusterTerminalStream(conn, cancel)
	send := func(kind, field, text string) {
		msg, _ := json.Marshal(map[string]string{"type": kind, field: text})
		stream.mu.Lock()
		defer stream.mu.Unlock()
		_ = conn.WriteMessage(websocket.TextMessage, msg)
	}
	send("output", "data", "Starting the terminal...\r\n")
	if err := waitForTerminal(ctx, client, h.Cluster.Namespace, name); err != nil {
		send("error", "message", err.Error())
		return
	}

	req := client.Clientset.CoreV1().RESTClient().Post().Resource("pods").Name(name).
		Namespace(h.Cluster.Namespace).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: "terminal", Stdin: true, Stdout: true, Stderr: true, TTY: true,
			Command: []string{"/bin/sh", "-c", terminalShell},
		}, scheme.ParameterCodec)
	exec, err := remotecommand.NewSPDYExecutor(client.Config, "POST", req.URL())
	if err == nil {
		err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{
			Stdin: stream, Stdout: stream, Stderr: stream, Tty: true, TerminalSizeQueue: stream,
		})
	}
	if err != nil && ctx.Err() == nil {
		send("error", "message", "terminal ended: "+err.Error())
	}
}

// waitForTerminal waits for the pod, and says what is wrong if it cannot start.
func waitForTerminal(ctx context.Context, client *k8s.Client, namespace, name string) error {
	ctx, cancel := context.WithTimeout(ctx, clusterTerminalStart)
	defer cancel()
	reason := "it did not start in time"
	for {
		pod, err := client.Clientset.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case err != nil && ctx.Err() == nil:
			return fmt.Errorf("the terminal pod is gone: %w", err)
		case err == nil && (pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded):
			return fmt.Errorf("the terminal pod stopped: %s %s", pod.Status.Reason, pod.Status.Message)
		case err == nil:
			for _, s := range pod.Status.ContainerStatuses {
				if s.State.Running != nil {
					return nil
				}
				if w := s.State.Waiting; w != nil && w.Reason != "ContainerCreating" {
					reason = strings.TrimSpace(w.Reason + " " + w.Message)
				}
			}
			for _, cond := range pod.Status.Conditions {
				if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse {
					reason = cond.Message
				}
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("the terminal could not start: " + reason)
		case <-time.After(time.Second):
		}
	}
}

// removeTerminal runs after the connection is gone, so it cannot use the request's context.
func (h *Handler) removeTerminal(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if client, err := h.Cluster.Client(ctx); err == nil {
		_ = client.Clientset.CoreV1().Pods(h.Cluster.Namespace).Delete(ctx, name, metav1.DeleteOptions{})
	}
}

// clusterTerminalStream adds window sizes to the plain terminal stream, and notices the
// browser leaving even while the shell is still starting.
type clusterTerminalStream struct {
	wsTerminalStream
	input io.Reader
	sizes chan remotecommand.TerminalSize
	done  <-chan struct{}
}

func newClusterTerminalStream(conn *websocket.Conn, cancel context.CancelFunc) *clusterTerminalStream {
	r, w := io.Pipe()
	done := make(chan struct{})
	s := &clusterTerminalStream{wsTerminalStream: wsTerminalStream{conn: conn}, input: r, sizes: make(chan remotecommand.TerminalSize, 1), done: done}
	typed := make(chan []byte, 256)
	go func() {
		defer w.Close()
		for {
			select {
			case b := <-typed:
				if _, err := w.Write(b); err != nil {
					return
				}
			case <-done:
				return
			}
		}
	}()
	go func() {
		defer cancel()
		defer close(done)
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg struct {
				Type, Data string
				Cols, Rows uint16
			}
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			switch {
			case msg.Type == "input":
				select {
				case typed <- []byte(msg.Data):
				default: // Nothing is reading: the shell has not started, or has hung.
				}
			case msg.Type == "resize" && msg.Cols > 0 && msg.Rows > 0:
				// Only the latest size matters.
				select {
				case <-s.sizes:
				default:
				}
				s.sizes <- remotecommand.TerminalSize{Width: msg.Cols, Height: msg.Rows}
			}
		}
	}()
	return s
}

func (s *clusterTerminalStream) Read(p []byte) (int, error) { return s.input.Read(p) }

// Next implements remotecommand.TerminalSizeQueue.
func (s *clusterTerminalStream) Next() *remotecommand.TerminalSize {
	select {
	case size := <-s.sizes:
		return &size
	case <-s.done:
		return nil
	}
}
