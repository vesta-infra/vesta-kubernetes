package services

import (
	"context"
	"fmt"
	"log"
	"time"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

const vestaSystemNS = "vesta-system"

type ScheduledDeploymentWorker struct {
	DB  *db.DB
	K8s *k8s.Client
}

func (w *ScheduledDeploymentWorker) Start(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	log.Println("[scheduler] Scheduled deployment worker started")
	for {
		select {
		case <-ctx.Done():
			log.Println("[scheduler] Worker stopped")
			return
		case <-ticker.C:
			w.processPending()
		}
	}
}

func (w *ScheduledDeploymentWorker) processPending() {
	// What is due during a move is run by the process that starts on the new database.
	if m, err := w.DB.GetMove(context.Background()); err == nil && m.Running() {
		return
	}
	items, err := w.DB.GetPendingScheduledDeployments(context.Background())
	if err != nil {
		log.Printf("[scheduler] Error fetching pending deployments: %v", err)
		return
	}

	for _, sd := range items {
		w.execute(sd)
	}
}

func (w *ScheduledDeploymentWorker) execute(sd db.ScheduledDeployment) {
	log.Printf("[scheduler] Executing scheduled deployment %s for app %s env %s", sd.ID, sd.AppID, sd.Environment)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := w.DB.UpdateScheduledDeploymentStatus(ctx, sd.ID, "running", ""); err != nil {
		log.Printf("[scheduler] Error updating status to running: %v", err)
		return
	}

	tag := sd.Tag
	if tag == "" {
		tag = "latest"
	}

	// Get the current VestaApp to patch per-environment image
	app, err := w.K8s.GetResource(ctx, k8s.VestaAppGVR, vestaSystemNS, sd.AppID)
	if err != nil {
		msg := fmt.Sprintf("Failed to get app: %v", err)
		log.Printf("[scheduler] %s", msg)
		_ = w.DB.UpdateScheduledDeploymentStatus(ctx, sd.ID, "failed", msg)
		return
	}

	spec, ok := app.Object["spec"].(map[string]interface{})
	if !ok {
		spec = map[string]interface{}{}
	}

	repo, err := applyScheduledImage(spec, sd, tag)
	if err != nil {
		log.Printf("[scheduler] Refused scheduled deployment %s: %v", sd.ID, err)
		_ = w.DB.UpdateScheduledDeploymentStatus(ctx, sd.ID, "failed", err.Error())
		return
	}

	app.Object["spec"] = spec
	_, err = w.K8s.UpdateResource(ctx, k8s.VestaAppGVR, vestaSystemNS, app)
	if err != nil {
		msg := fmt.Sprintf("Failed to deploy: %v", err)
		log.Printf("[scheduler] %s", msg)
		_ = w.DB.UpdateScheduledDeploymentStatus(ctx, sd.ID, "failed", msg)
		return
	}

	deployed := fmt.Sprintf("%s:%s", repo, tag)
	_ = w.DB.UpdateScheduledDeploymentStatus(ctx, sd.ID, "completed", "Deployed "+deployed)
	log.Printf("[scheduler] Completed scheduled deployment %s", sd.ID)
}

// applyScheduledImage writes a scheduled deployment's image into an app's spec and returns
// the repository it deploys from.
//
// The project is compared again here: the app may have moved since, and a deployment
// scheduled before the API checked could name any project's app.
func applyScheduledImage(spec map[string]interface{}, sd db.ScheduledDeployment, tag string) (string, error) {
	if project, _ := spec["project"].(string); project != sd.ProjectID {
		return "", fmt.Errorf("app %s is not in project %s", sd.AppID, sd.ProjectID)
	}

	repo := sd.Image
	if repo == "" {
		if imageSpec, ok := spec["image"].(map[string]interface{}); ok {
			repo, _ = imageSpec["repository"].(string)
		}
	}
	setImage := func(owner map[string]interface{}) {
		image, _ := owner["image"].(map[string]interface{})
		if image == nil {
			image = map[string]interface{}{}
		}
		if repo != "" {
			image["repository"] = repo
		}
		image["tag"] = tag
		owner["image"] = image
	}

	if sd.Environment == "" {
		setImage(spec)
		return repo, nil
	}
	envs, _ := spec["environments"].([]interface{})
	for _, raw := range envs {
		env, _ := raw.(map[string]interface{})
		if name, _ := env["name"].(string); env != nil && name == sd.Environment {
			// Only this environment. spec.image is what the others fall back to, so writing
			// it here would deploy to them too.
			setImage(env)
			return repo, nil
		}
	}
	return "", fmt.Errorf("app %s no longer has an environment %q", sd.AppID, sd.Environment)
}
