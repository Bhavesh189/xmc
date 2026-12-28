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

import unittest

from chart_test_lib import render_template, require_helm

REDIS_DEPLOYMENT = "templates/redis/deployment.yaml"
REDIS_SERVICE = "templates/redis/service.yaml"
ESS_CONFIGMAP = "templates/ess/configmap.yaml"
ACTUATOR_CONFIGMAP = "templates/actuator/configmap.yaml"
HEALTH_CONFIGMAP = "templates/health-service/configmap.yaml"
COMPONENTS_CONFIGMAP = "templates/components/configmap.yaml"


class RedisInClusterTest(unittest.TestCase):
    """Covers in-cluster Redis Deployment, Service, and redisAddr routing."""

    @classmethod
    def setUpClass(cls) -> None:
        require_helm()

    def test_disabled_by_default_and_on_string_false(self) -> None:
        """Default and string 'false' omit in-cluster Redis and preserve redisAddr."""
        for values in (
            {"redisAddr": "10.0.0.5:6379"},
            {"redis.inCluster.enabled": "false", "redisAddr": "10.0.0.5:6379"},
        ):
            with self.subTest(values=values):
                self.assertNotIn("kind: Deployment", render_template(REDIS_DEPLOYMENT, values))
                self.assertNotIn("kind: Service", render_template(REDIS_SERVICE, values))
                self.assertIn(
                    'redis_addr: "10.0.0.5:6379"',
                    render_template(ESS_CONFIGMAP, values),
                )
                self.assertIn(
                    'redis_addr: "10.0.0.5:6379"',
                    render_template(ACTUATOR_CONFIGMAP, values),
                )
                self.assertIn(
                    'health_redis_addr: "10.0.0.5:6379"',
                    render_template(HEALTH_CONFIGMAP, values),
                )
                self.assertIn(
                    'REDIS_ADDR: "10.0.0.5:6379"',
                    render_template(COMPONENTS_CONFIGMAP, values),
                )

    def test_enabled_renders_deployment_service_and_routes_services(self) -> None:
        """Enabling redis.inCluster renders secured manifests and routes all services."""
        for namespace in ("xmc", "custom-xmc-ns"):
            values = {
                "redis.inCluster.enabled": "true",
                "redisAddr": "10.0.0.5:6379",
                "healthServiceDeployment.enabled": "true",
            }
            expected_addr = f"redis-service.{namespace}.svc.cluster.local:6379"
            with self.subTest(namespace=namespace):
                dep = render_template(REDIS_DEPLOYMENT, values, namespace=namespace)
                self.assertIn("kind: Deployment", dep)
                self.assertIn(f"namespace: {namespace}", dep)
                self.assertIn('image: "redis:6-alpine"', dep)
                self.assertIn("automountServiceAccountToken: false", dep)
                self.assertIn("runAsNonRoot: true", dep)
                self.assertIn("runAsUser: 999", dep)
                self.assertIn("readOnlyRootFilesystem: true", dep)
                self.assertIn("allowPrivilegeEscalation: false", dep)
                self.assertIn("name: redis-secret", dep)
                self.assertIn("key: redis-password", dep)
                self.assertIn("- --requirepass", dep)
                self.assertIn("- $(REDIS_PASSWORD)", dep)
                self.assertIn("tcpSocket:", dep)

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

    def test_custom_image_and_resources_overrides(self) -> None:
        """Custom redis.inCluster.image and resources override defaults."""
        values = {
            "redis.inCluster.enabled": "true",
            "redis.inCluster.image": "redis:7.2-alpine",
            "redis.inCluster.resources.requests.cpu": "250m",
            "redis.inCluster.resources.limits.memory": "1Gi",
        }
        dep = render_template(REDIS_DEPLOYMENT, values)
        self.assertIn('image: "redis:7.2-alpine"', dep)
        self.assertIn('cpu: "250m"', dep)
        self.assertIn('memory: "1Gi"', dep)


if __name__ == "__main__":
    unittest.main()
