package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
	"kubernetes.getvesta.sh/api/internal/models"
)

// setInUIAnnotation lists what an admin has set in the UI on something the Helm chart also
// renders. The chart reads it back (vestaconfig.yaml, ui-ingress.yaml) and keeps the live
// value of those fields, so `helm upgrade` does not put the installed ones back.
const setInUIAnnotation = "kubernetes.getvesta.sh/set-in-ui"

var (
	errNoVestaConfig    = errors.New("no VestaConfig found; install the Helm chart first")
	errManyVestaConfigs = errors.New("more than one VestaConfig exists; Vesta reads an arbitrary one, so this cannot be set safely")
)

// vestaConfig returns the one VestaConfig. The operator reads the first one listed, so with
// several there is no telling which would take effect.
func (h *Handler) vestaConfig(ctx context.Context) (*unstructured.Unstructured, error) {
	list, err := h.K8s.ListResources(ctx, k8s.VestaConfigGVR, "", "")
	if err != nil {
		return nil, err
	}
	switch len(list.Items) {
	case 0:
		return nil, errNoVestaConfig
	case 1:
		return &list.Items[0], nil
	}
	return nil, errManyVestaConfigs
}

// patchVestaConfig merges spec into the VestaConfig and records that fields were set in the
// UI. A nil value removes a field, and that sticks through an upgrade too.
func (h *Handler) patchVestaConfig(ctx context.Context, spec map[string]interface{}, fields ...string) error {
	for attempt := 0; ; attempt++ {
		cfg, err := h.vestaConfig(ctx)
		if err != nil {
			return err
		}
		patch, err := json.Marshal(map[string]interface{}{
			"metadata": map[string]interface{}{
				// So that two saves at once cannot lose each other's record.
				"resourceVersion": cfg.GetResourceVersion(),
				"annotations":     map[string]interface{}{setInUIAnnotation: addSetInUI(cfg, fields...)},
			},
			"spec": spec,
		})
		if err != nil {
			return err
		}
		_, err = h.K8s.PatchClusterResource(ctx, k8s.VestaConfigGVR, cfg.GetName(), patch)
		if apierrors.IsConflict(err) && attempt < 3 {
			continue
		}
		return err
	}
}

func addSetInUI(o *unstructured.Unstructured, fields ...string) string {
	all := append([]string{}, fields...)
	for _, f := range strings.Split(o.GetAnnotations()[setInUIAnnotation], ",") {
		if f != "" {
			all = append(all, f)
		}
	}
	slices.Sort(all)
	return strings.Join(slices.Compact(all), ",")
}

func respondConfigError(c *gin.Context, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, errNoVestaConfig):
		code = http.StatusNotFound
	case errors.Is(err, errManyVestaConfigs), apierrors.IsConflict(err):
		code = http.StatusConflict
	}
	c.JSON(code, models.ErrorResponse{Code: code, Message: err.Error()})
}
