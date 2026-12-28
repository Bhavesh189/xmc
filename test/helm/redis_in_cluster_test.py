# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Helm template tests for the opt-in in-cluster Redis fallback."""

import re
import unittest

from chart_test_lib import render_template, require_helm

REDIS_DEPLOYMENT = "templates/redis/deployment.yaml"
REDIS_SERVICE = "templates/redis/service.yaml"
REDIS_NETWORK_POLICY = "templates/redis/networkpolicy.yaml"
REDIS_SECRET = "templates/ess/redis.yaml"
ESS_CONFIGMAP = "templates/ess/configmap.yaml"
ESS_DEPLOYMENT = "templates/ess/deployment.yaml"
ACTUATOR_CONFIGMAP = "templates/actuator/configmap.yaml"
ACTUATOR_DEPLOYMENT = "templates/actuator/deployment.yaml"
HEALTH_CONFIGMAP = "templates/health-service/configmap.yaml"
HEALTH_DEPLOYMENT = "templates/health-service/deployment.yaml"
COMPONENTS_CONFIGMAP = "templates/components/configmap.yaml"

PINNED_REDIS_IMAGE = (
    "redis:6.2.24-alpine@sha256:3f9c6e23ed6bea3b41d0ef709fc164c1a0b7c00d5a21a60e0e9c33ada5496881"
)
REDIS_SECRET_CHECKSUM_RE = re.compile(r"checksum/redis-secret:\s*([0-9a-f]{64})\b")


def _redis_secret_checksum(manifest: str) -> str:
    """Extracts the checksum/redis-secret pod annotation digest."""
    match = REDIS_SECRET_CHECKSUM_RE.search(manifest)
    if match is None:
        raise AssertionError("checksum/redis-secret annotation not found in manifest")
    return match.group(1)


class RedisInClusterTest(unittest.TestCase):
    """Covers in-cluster Redis Deployment, Service, NetworkPolicy, secret guard, and routing."""

    @classmethod
    def setUpClass(cls) -> None:
        require_helm()

    def test_disabled_by_default_and_on_string_false(self) -> None:
        """Default and string 'false' omit in-cluster Redis and preserve redisAddr."""
        cases: tuple[tuple[dict[str, str], dict[str, str] | None], ...] = (
            ({"redisAddr": "10.0.0.5:6379", "healthServiceDeployment.enabled": "true"}, None),
            (
                {"redisAddr": "10.0.0.5:6379", "healthServiceDeployment.enabled": "true"},
                {"redis.inCluster.enabled": "false"},
            ),
        )
        for values, string_values in cases:
            with self.subTest(values=values, string_values=string_values):
                self.assertNotIn(
                    "kind: Deployment",
                    render_template(REDIS_DEPLOYMENT, values, string_values=string_values),
                )
                self.assertNotIn(
                    "kind: Service",
                    render_template(REDIS_SERVICE, values, string_values=string_values),
                )
                self.assertNotIn(
                    "kind: NetworkPolicy",
                    render_template(REDIS_NETWORK_POLICY, values, string_values=string_values),
                )
                self.assertIn(
                    'redis_addr: "10.0.0.5:6379"',
                    render_template(ESS_CONFIGMAP, values, string_values=string_values),
                )
                self.assertIn(
                    'redis_addr: "10.0.0.5:6379"',
                    render_template(ACTUATOR_CONFIGMAP, values, string_values=string_values),
                )
                self.assertIn(
                    'health_redis_addr: "10.0.0.5:6379"',
                    render_template(HEALTH_CONFIGMAP, values, string_values=string_values),
                )
                self.assertIn(
                    'REDIS_ADDR: "10.0.0.5:6379"',
                    render_template(COMPONENTS_CONFIGMAP, values, string_values=string_values),
                )
                for client_tpl in (ESS_DEPLOYMENT, ACTUATOR_DEPLOYMENT, HEALTH_DEPLOYMENT):
                    self.assertNotIn(
                        "checksum/redis-secret",
                        render_template(
                            client_tpl,
                            {**values, "essDeployment.enabled": "true"},
                            string_values=string_values,
                        ),
                    )

    def test_non_dev_rejects_missing_or_default_password(self) -> None:
        """Non-dev deployments fail closed on empty, placeholder, short, or control-char passwords."""
        invalid_overrides: tuple[tuple[str, dict[str, str], dict[str, str] | None], ...] = (
            ("chart default placeholder", {}, None),
            ("empty string", {"redisPassword": ""}, None),
            ("whitespace only", {"redisPassword": "   "}, None),
            ("placeholder value", {"redisPassword": "YOUR_REDIS_PASSWORD"}, None),
            ("lowercase placeholder", {"redisPassword": "your_redis_password"}, None),
            ("legacy hardcoded default", {"redisPassword": "default-redis-password-12345"}, None),
            ("null string", {}, {"redisPassword": "null"}),
            ("too short", {"redisPassword": "short-secret"}, None),
            ("control character", {}, {"redisPassword": "valid-length-pw\nwith-newline"}),
            ("string isDevEnvironment=false", {"redisPassword": ""}, {"isDevEnvironment": "false"}),
        )
        for label, extra, string_values in invalid_overrides:
            values = {"redis.inCluster.enabled": "true", **extra}
            for template in (REDIS_DEPLOYMENT, REDIS_SECRET):
                with self.subTest(case=label, template=template):
                    with self.assertRaisesRegex(
                        RuntimeError,
                        "redisPassword must",
                    ):
                        render_template(template, values, string_values=string_values)

    def test_dev_environment_allows_default_password(self) -> None:
        """Development environments (isDevEnvironment=true) allow default fallback passwords."""
        values = {
            "redis.inCluster.enabled": "true",
            "isDevEnvironment": "true",
            "redisPassword": "",
        }
        dep = render_template(REDIS_DEPLOYMENT, values)
        self.assertIn("kind: Deployment", dep)
        secret = render_template(REDIS_SECRET, values)
        self.assertIn('redis-password: "default-redis-password-12345"', secret)

    def test_enabled_renders_hardened_manifests_and_routes_services(self) -> None:
        """Enabling redis.inCluster renders secured manifests, NetworkPolicy, and routes."""
        for namespace in ("xmc", "custom-xmc-ns"):
            values = {
                "redis.inCluster.enabled": "true",
                "redisPassword": "strong-test-redis-secret",
                "redisAddr": "10.0.0.5:6379",
                "healthServiceDeployment.enabled": "true",
            }
            expected_addr = f"redis-service.{namespace}.svc.cluster.local:6379"
            with self.subTest(namespace=namespace):
                dep = render_template(REDIS_DEPLOYMENT, values, namespace=namespace)
                self.assertIn("kind: Deployment", dep)
                self.assertIn(f"namespace: {namespace}", dep)
                self.assertIn("type: Recreate", dep)
                self.assertIn(f'image: "{PINNED_REDIS_IMAGE}"', dep)
                self.assertIn("automountServiceAccountToken: false", dep)
                self.assertIn("runAsNonRoot: true", dep)
                self.assertIn("runAsUser: 999", dep)
                self.assertIn("readOnlyRootFilesystem: true", dep)
                self.assertIn("allowPrivilegeEscalation: false", dep)
                self.assertIn("name: redis-secret", dep)
                self.assertIn("key: redis-password", dep)
                self.assertIn("name: init-redis-config", dep)
                self.assertIn("redis-server", dep)
                self.assertIn("/run/redis/redis.conf", dep)
                self.assertNotIn("--requirepass", dep)
                self.assertIn("maxmemory 384mb", dep)
                self.assertIn("maxmemory-policy noeviction", dep)
                self.assertIn("cat <<'EOF' >> /run/redis/redis.conf", dep)
                self.assertIn('rename-command FLUSHALL ""', dep)
                self.assertIn('rename-command CONFIG ""', dep)
                self.assertIn('rename-command ACL ""', dep)
                self.assertNotIn("rename-command EVAL", dep)
                self.assertIn("sizeLimit: 64Mi", dep)
                self.assertIn("sizeLimit: 1Mi", dep)
                self.assertIn('REDISCLI_AUTH="$REDIS_PASSWORD" exec redis-cli ping', dep)
                _redis_secret_checksum(dep)

                svc = render_template(REDIS_SERVICE, values, namespace=namespace)
                self.assertIn("kind: Service", svc)
                self.assertIn("name: redis-service", svc)
                self.assertIn(f"namespace: {namespace}", svc)
                self.assertIn("type: ClusterIP", svc)
                self.assertIn("port: 6379", svc)

                self.assertIn(
                    f'redis_addr: "{expected_addr}"',
                    render_template(ESS_CONFIGMAP, values, namespace=namespace),
                )
                self.assertIn(
                    f'redis_addr: "{expected_addr}"',
                    render_template(ACTUATOR_CONFIGMAP, values, namespace=namespace),
                )
                self.assertIn(
                    f'health_redis_addr: "{expected_addr}"',
                    render_template(HEALTH_CONFIGMAP, values, namespace=namespace),
                )
                self.assertIn(
                    f'REDIS_ADDR: "{expected_addr}"',
                    render_template(COMPONENTS_CONFIGMAP, values, namespace=namespace),
                )

    def test_network_policy_restricts_clients_to_core_and_hpo(self) -> None:
        """NetworkPolicy allows only core-plane and HPO pods on TCP 6379 and denies egress."""
        for namespace in ("xmc", "custom-xmc-ns"):
            values = {
                "redis.inCluster.enabled": "true",
                "redisPassword": "strong-test-redis-secret",
            }
            with self.subTest(namespace=namespace):
                netpol = render_template(REDIS_NETWORK_POLICY, values, namespace=namespace)
                self.assertIn("kind: NetworkPolicy", netpol)
                self.assertIn("name: redis-network-policy", netpol)
                self.assertIn(f"namespace: {namespace}", netpol)
                self.assertIn("- Ingress", netpol)
                self.assertIn("- Egress", netpol)
                self.assertIn("app: experiment-state-server", netpol)
                self.assertIn("app: actuator", netpol)
                self.assertIn("app: health-service", netpol)
                self.assertIn("app: xmc-study-controller", netpol)
                self.assertNotIn("xmc.google.com/redis-client", netpol)
                self.assertIn("port: 6379", netpol)
                self.assertIn("egress: []", netpol)

    def test_secret_rotation_updates_checksum_on_redis_and_clients(self) -> None:
        """Rotating redisPassword updates checksum/redis-secret on Redis and client Deployments."""
        base = {
            "redis.inCluster.enabled": "true",
            "essDeployment.enabled": "true",
            "healthServiceDeployment.enabled": "true",
            "redisPassword": "initial-secret-value",
        }
        rotated = {**base, "redisPassword": "rotated-secret-value"}
        for template in (REDIS_DEPLOYMENT, ESS_DEPLOYMENT, ACTUATOR_DEPLOYMENT, HEALTH_DEPLOYMENT):
            with self.subTest(template=template):
                before = _redis_secret_checksum(render_template(template, base))
                after = _redis_secret_checksum(render_template(template, rotated))
                self.assertNotEqual(before, after)

    def test_custom_image_and_resources_overrides(self) -> None:
        """Custom redis.inCluster.image, maxmemory, and resources override defaults."""
        values = {
            "redis.inCluster.enabled": "true",
            "redisPassword": "strong-test-redis-secret",
            "redis.inCluster.image": "redis:7.2-alpine",
            "redis.inCluster.maxmemory": "768mb",
            "redis.inCluster.resources.requests.cpu": "250m",
            "redis.inCluster.resources.limits.memory": "1Gi",
        }
        dep = render_template(REDIS_DEPLOYMENT, values)
        self.assertIn('image: "redis:7.2-alpine"', dep)
        self.assertIn("maxmemory 768mb", dep)
        self.assertIn('cpu: "250m"', dep)
        self.assertIn('memory: "1Gi"', dep)

    def test_rejects_invalid_maxmemory_values(self) -> None:
        """Rejects unsafe or non-positive redis.inCluster.maxmemory in both dev and non-dev."""
        invalid_maxmemory: tuple[tuple[str, str], ...] = (
            ("shell command substitution", "384mb $(id)"),
            ("newline directive injection", "384mb\nrename-command CONFIG CONFIG"),
            ("zero disables cap", "0"),
            ("non-numeric", "unlimited"),
            ("whitespace", "   "),
        )
        for is_dev in ("false", "true"):
            for label, maxmemory in invalid_maxmemory:
                with self.subTest(is_dev=is_dev, case=label):
                    with self.assertRaisesRegex(
                        RuntimeError,
                        "redis.inCluster.maxmemory must be a positive Redis memory size",
                    ):
                        render_template(
                            REDIS_DEPLOYMENT,
                            {
                                "redis.inCluster.enabled": "true",
                                "isDevEnvironment": is_dev,
                                "redisPassword": "strong-test-redis-secret",
                            },
                            string_values={"redis.inCluster.maxmemory": maxmemory},
                        )


if __name__ == "__main__":
    unittest.main()
