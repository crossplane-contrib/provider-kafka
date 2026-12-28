#!/usr/bin/env bash
# Runs a Kafka CLI tool in the broker pod, for example: kafka.sh acls --list
# It logs in as the dev admin user, or as KAFKA_USERNAME with KAFKA_PASSWORD when both are set.
set -euo pipefail

kubectl=${KUBECTL:-kubectl}
tool=$1
shift

username=${KAFKA_USERNAME:-user}
password=${KAFKA_PASSWORD:-$("$kubectl" -n kafka-cluster get secret user -o jsonpath='{.data.password}' | base64 -d)}

"$kubectl" -n kafka-cluster exec -i dev-broker-0 -c kafka -- \
  "/opt/kafka/bin/kafka-${tool}.sh" --bootstrap-server dev-kafka-plain-bootstrap:9092 --command-config /dev/stdin "$@" <<EOF
security.protocol=SASL_PLAINTEXT
sasl.mechanism=SCRAM-SHA-512
sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username="${username}" password="${password}";
EOF
