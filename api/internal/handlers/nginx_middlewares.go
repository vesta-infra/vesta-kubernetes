package handlers

import (
	"context"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

// middlewareNotice tells the person attaching a middleware that it does less than it says.
type middlewareNotice struct {
	// Active is false when the middleware does nothing at all here.
	Active  bool   `json:"active"`
	Message string `json:"message"`
}

// nginxMiddlewareNotice mirrors the operator's nginxSupport, which decides what is applied.
func nginxMiddlewareNotice(spec map[string]interface{}) *middlewareNotice {
	kind := getNestedString(spec, "type")
	body, _ := spec[bodyFieldForType[kind]].(map[string]interface{})
	switch kind {
	case "rateLimit":
		source, _ := body["sourceCriterion"].(map[string]interface{})
		header, _ := source["requestHeaderName"].(string)
		if source["requestHost"] == true || (header != "" && !isClientIPHeader(header)) {
			return &middlewareNotice{false, "NGINX can only rate limit by client IP, so this one is not applied"}
		}
		return nil
	case "basicAuth":
		message := "On NGINX, each password check holds up other apps too. Use this only on low-traffic apps"
		if body["removeHeader"] == true {
			message += ". The Authorization header still reaches the app"
		}
		return &middlewareNotice{true, message}
	case "ipAllowList":
		return nil
	case "headers":
		if origins, _ := body["accessControlAllowOriginList"].([]interface{}); len(origins) == 0 {
			return &middlewareNotice{false, "Only the CORS settings of a headers middleware work on NGINX, and this one has none"}
		}
		for key := range body {
			switch key {
			case "accessControlAllowOriginList", "accessControlAllowMethods", "accessControlAllowHeaders",
				"accessControlAllowCredentials", "accessControlExposeHeaders", "accessControlMaxAge", "addVaryHeader":
			default:
				return &middlewareNotice{true, "On NGINX only the CORS settings apply; the other headers are not sent"}
			}
		}
		return nil
	}
	return &middlewareNotice{false, fmt.Sprintf("%s middlewares need Traefik and do nothing on NGINX", kind)}
}

func isClientIPHeader(name string) bool {
	return strings.EqualFold(name, "X-Forwarded-For") || strings.EqualFold(name, "X-Real-Ip")
}

// middlewareNotices covers an environment's attached middlewares, keyed by name.
func (h *Handler) middlewareNotices(ctx context.Context, controller string, names []string) map[string]*middlewareNotice {
	out := map[string]*middlewareNotice{}
	if controller != "nginx" && controller != "other" {
		return out
	}
	haveAuth := false
	for _, name := range names {
		if controller == "other" {
			out[name] = &middlewareNotice{false, "Middlewares need Traefik or NGINX as the ingress controller"}
			continue
		}
		mw, err := h.K8s.GetResource(ctx, k8s.VestaMiddlewareGVR, vestaSystemNS, name)
		if err != nil {
			continue
		}
		spec, _, _ := unstructured.NestedMap(mw.Object, "spec")
		notice := nginxMiddlewareNotice(spec)
		if getNestedString(spec, "type") == "basicAuth" {
			if haveAuth {
				notice = &middlewareNotice{false, "NGINX applies only the first basic auth in the list"}
			}
			haveAuth = true
		}
		if notice != nil {
			out[name] = notice
		}
	}
	return out
}
