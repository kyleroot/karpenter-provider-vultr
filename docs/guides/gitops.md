---
title: GitOps installs
weight: 8
---

# GitOps installs

**Not yet tested live.** The chart has not been installed on a real cluster, by these tools or by hand, and **no container image is published yet**: until one is, set `controller.image` to an image you built (see [Installation](../installation.md)). The manifests below have not been run with Argo CD or Flux. The chart values they set are checked to exist.

Replace `<your VKE cluster id>`, and `main` with a commit you have looked at: a branch moves, and there is no release to name yet.

## The API key

The chart reads the Vultr API key from a Secret. The key gives access to the whole Vultr account, so it does not belong in Git in plain text. Two common ways to have the Secret made:

With [External Secrets](https://external-secrets.io), from a store you already use. This assumes a ClusterSecretStore named `main` that holds the key under `vultr/karpenter`:

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: vultr-api-key
  namespace: karpenter
spec:
  refreshInterval: 1h
  secretStoreRef:
    kind: ClusterSecretStore
    name: main
  target:
    name: vultr-api-key
  data:
    - secretKey: api-key
      remoteRef:
        key: vultr/karpenter
        property: api-key
```

With [Sealed Secrets](https://github.com/bitnami-labs/sealed-secrets), encrypted for your cluster and then safe to commit:

```sh
kubectl create secret generic vultr-api-key --namespace karpenter \
  --from-literal=api-key="$VULTR_API_KEY" --dry-run=client -o yaml |
  kubeseal --format yaml > vultr-api-key-sealed.yaml
```

The controller reads the key when it starts. After changing it, restart the controller: `kubectl -n karpenter rollout restart deployment karpenter`.

## With Argo CD

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: karpenter
  namespace: argocd
spec:
  project: default
  source:
    repoURL: https://github.com/kyleroot/karpenter-provider-vultr
    targetRevision: main
    path: charts/karpenter-provider-vultr
    helm:
      releaseName: karpenter
      valuesObject:
        vultr:
          clusterID: <your VKE cluster id>
          apiKey:
            existingSecret: vultr-api-key
  destination:
    server: https://kubernetes.default.svc
    namespace: karpenter
  syncPolicy:
    automated:
      prune: false
    syncOptions:
      - CreateNamespace=true
      - ServerSideApply=true
```

Argo CD applies a chart's `crds/` directory along with the rest unless told to skip it, on upgrades too, so there is no separate step for the CRDs. `ServerSideApply` is there because Karpenter's CRDs are large.

## With Flux

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata:
  name: karpenter-provider-vultr
  namespace: flux-system
spec:
  interval: 1h
  url: https://github.com/kyleroot/karpenter-provider-vultr
  ref:
    branch: main
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: karpenter
  namespace: flux-system
spec:
  interval: 1h
  releaseName: karpenter
  targetNamespace: karpenter
  install:
    createNamespace: true
    crds: CreateReplace
  upgrade:
    # Helm alone does not upgrade CRDs.
    crds: CreateReplace
  chart:
    spec:
      chart: charts/karpenter-provider-vultr
      # The chart's version stays the same between commits for now.
      reconcileStrategy: Revision
      sourceRef:
        kind: GitRepository
        name: karpenter-provider-vultr
  values:
    vultr:
      clusterID: <your VKE cluster id>
      apiKey:
        existingSecret: vultr-api-key
```

The namespace has to exist before the Secret can be put in it. If a tool other than Flux makes the Secret, create the namespace first.

## NodePools

Keep the VultrNodeClass and NodePools in a second Application or Kustomization that depends on the first, since they need the CRDs. Three cautions:

- **Deleting a NodePool deletes its nodes.** With pruning on, removing or renaming a NodePool's file does that. Consider leaving pruning off for them.
- **NodeClaims are Karpenter's.** Do not put them in Git.
- **To uninstall, remove the NodePools first** and wait until `kubectl get nodeclaims` is empty, then remove the chart. The other way round leaves node pools on Vultr that nobody deletes and that are billed (see [Installation](../installation.md#remove-everything)).
