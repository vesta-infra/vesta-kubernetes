# Cluster-side steps (run these yourself)

The lab never touches the cluster directly. These are the only cluster steps it needs.

## 1. Start the kind node and restore its kube context

    export KUBECONFIG=~/.kube/config     # never whatever your shell profile points at
    podman start local-cluster-control-plane
    KIND_EXPERIMENTAL_PROVIDER=podman kind export kubeconfig --name local-cluster
    kubectl config use-context kind-local-cluster
    kubectl get nodes

`kind get clusters` can fail on podman even when the cluster is fine; `export kubeconfig`
is what matters.

## 2. Let containerd pull from the lab registry over plain HTTP

CI pushes to `registry:5000` (a container on the same podman network as the node). The
kubelet pulls through containerd on the node, which refuses plain HTTP unless told
otherwise:

    podman exec local-cluster-control-plane sh -c '
      grep -q config_path /etc/containerd/config.toml || echo "WARNING: containerd has no config_path; hosts.toml will be ignored"
      mkdir -p /etc/containerd/certs.d/registry:5000
      cat > /etc/containerd/certs.d/registry:5000/hosts.toml <<EOF
    server = "http://registry:5000"
    [host."http://registry:5000"]
      capabilities = ["pull", "resolve", "push"]
      skip_verify = true
    EOF'

No containerd restart is needed: `certs.d` is read on every pull.

Check the node resolves and reaches it:

    podman exec local-cluster-control-plane crictl pull registry:5000/sample-dockerfile:<sha8>

## 3. Check pods can reach the lab (builds clone from Gitea and push to the registry)

    kubectl run labnet --rm -it --restart=Never --image=curlimages/curl -- \
      sh -c 'curl -s http://gitea:3300/api/healthz; curl -s http://registry:5000/v2/'

If names do not resolve from a pod, CoreDNS is not forwarding to the podman network's DNS.
That gets recorded as a finding; it is not something to fix in Vesta.
