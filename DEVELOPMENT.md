# Development

Usually the only command you need to run is `make review`.

## Setting up a Development Kafka Cluster

The following instructions will setup a development environment where you will have a locally running Kafka
installation (SASL-Plain enabled). To change the configuration of your instance further, please see available helm
parameters [here](https://github.com/bitnami/charts/tree/master/bitnami/kafka/#installing-the-chart).

> steps 1-5 can be done with `make test`

1. (Optional) Create a local [kind](https://kind.sigs.k8s.io/) cluster unless you want to develop against an existing
   k8s cluster.

   > Or simply run: `make kind-setup` or `make integration-tests.init` for steps 1-2.

2. Run `make kind-kafka-setup` or manually as follows:

    Install the [Kafka helm chart](https://bitnami.com/stack/kafka/helm):

    ```shell
    helm repo add bitnami https://charts.bitnami.com/bitnami
    helm repo update bitnami
    helm upgrade --install kafka-dev -n kafka-cluster bitnami/kafka \
      --create-namespace \
      --version 32.4.3 \
      --set image.repository=bitnamilegacy/kafka \
      --set auth.clientProtocol=sasl \
      --set deleteTopicEnable=true \
      --set authorizerClassName="kafka.security.authorizer.AclAuthorizer" \
      --set controller.replicaCount=1 \
      --wait
    ```

    Username is `user1`, obtain password using the following:

    ```shell
    export KAFKA_PASSWORD=$(kubectl get secret kafka-dev-user-passwords -oyaml | yq '.data.client-passwords | @base64d')
    ```

    Create the Kubernetes secret to be used by the `ProviderConfig` with:

    ```shell
    cat <<EOF > /tmp/creds.json
    {
      "brokers": [
          "kafka-dev-controller-headless.kafka-cluster.svc:9092"
      ],
      "sasl": {
          "mechanism": "PLAIN",
          "username": "user1",
          "password": "${KAFKA_PASSWORD}"
      }
    }
    EOF

    kubectl -n kafka-cluster create secret generic kafka-creds \
      --from-file=credentials=/tmp/creds.json
    ```

3. Install [kubefwd](https://github.com/txn2/kubefwd#os).

4. Run `kubefwd` for `kafka-cluster` namespace which will make internal k8s services locally accessible:

    ```console
    sudo kubefwd svc -n kafka-cluster -c ~/.kube/config
    ```

5. To run tests, use the `KAFKA_PASSWORD` environment variable from step 2

6. (optional) Install the [kafka cli](https://github.com/twmb/kcl) and:

    1. Create a config file for the client with:

        ```shell
        cat <<EOF > ~/.kcl/config.toml
        seed_brokers = ["kafka-dev-controller-0.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092","kafka-dev-controller-1.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092","kafka-dev-controller-2.kafka-dev-controller-headless.kafka-cluster.svc.cluster.local:9092"]
        timeout_ms = 10000
        [sasl]
        method = "plain"
        user = "user1"
        pass = "${KAFKA_PASSWORD}"
        EOF
        ```

    2. Verify that cli could talk to the Kafka cluster:

        ```shell
        export  KCL_CONFIG_DIR=~/.kcl

        kcl metadata --all
        ```

7. (optional) or deploy [RedPanda console](https://github.com/redpanda-data/console) with:

    ```shell
    kubectl create -f - <<EOF
    apiVersion: apps/v1
    kind: Deployment
    metadata:
      name: rp-console
    spec:
      replicas: 1
      selector:
        matchLabels:
          app: rp-console
      template:
        metadata:
          labels:
          app: rp-console
        spec:
          containers:
            - name: rp-console
              image: docker.redpanda.com/redpandadata/console:latest
              ports:
                - containerPort: 8001
              env:
                - name: KAFKA_TLS_ENABLED
                  value: "false"
                - name: KAFKA_SASL_ENABLED
                  value: "true"
                - name: KAFKA_SASL_USERNAME
                  value: user1
                - name: KAFKA_SASL_PASSWORD
                  value: ${KAFKA_PASSWORD}
                - name: KAFKA_BROKERS
                  value: kafka-dev-controller-headless.kafka-cluster.svc:9092
    EOF
    ```

## Building and Running the provider locally

Run against a Kubernetes cluster:

```yaml
# Install CRD and run provider locally (out-of-cluster)
make dev

# Create a ProviderConfig pointing to the local Kafka cluster
kubectl apply -f - <<EOF
apiVersion: kafka.m.crossplane.io/v1alpha1
kind: ClusterProviderConfig
metadata:
  name: default
spec:
  credentials:
    secretRef:
      key: credentials
      name: kafka-creds
      namespace: kafka-cluster
    source: Secret
EOF
```

## Building and deploying the provider in-cluster

Build the provider image and deploy it as a Crossplane Provider package in the
kind cluster:

```console
make local-deploy
```

Do the same, add a Kafka cluster and run the [chainsaw](https://kyverno.github.io/chainsaw/) end-to-end tests in
`e2e/tests`:

```console
make e2e
```

Once that is up, `make e2e.run` runs only the tests.

Build package:

```console
make build
```

Build image:

```console
make image
```

Push image:

```console
make push
```
