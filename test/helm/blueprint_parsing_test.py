# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#      http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Hermetic unit tests for blueprint module extraction and set_values parsing."""

import importlib.util
import re
import unittest

from chart_test_lib import (
    BLUEPRINT_PATH,
    extract_module_block,
    find_repo_file,
    parse_set_values,
)

DEPLOYMENT_TEMPLATE_PATH = "deploy/ctk_v2/xmc-deployment-template.yaml"

POSTGRES_CTK_WIRING: tuple[tuple[str, str, str], ...] = (
    (
        r'^  postgres_existing_secret:\s*""',
        "database.postgres.existingSecret",
        "$(vars.postgres_existing_secret)",
    ),
    (
        r'^  postgres_existing_secret_password_key:\s*"postgres-password"',
        "database.postgres.existingSecretPasswordKey",
        "$(vars.postgres_existing_secret_password_key)",
    ),
    (
        r"^  postgres_max_conns:\s*0\b",
        "database.postgres.maxConns",
        "$(vars.postgres_max_conns)",
    ),
    (
        r'^  postgres_ca_cert_configmap:\s*""',
        "database.postgres.caCertConfigMap",
        "$(vars.postgres_ca_cert_configmap)",
    ),
    (
        r'^  postgres_ca_cert_key:\s*"ca\.crt"',
        "database.postgres.caCertKey",
        "$(vars.postgres_ca_cert_key)",
    ),
)


class BlueprintParsingTest(unittest.TestCase):
    """Covers blueprint module extraction and set_values parsing without requiring helm."""

    def test_extract_module_block_and_parse_set_values_edge_cases(self) -> None:
        """Covers comments, quotes, spaces, # in quoted strings, multibyte values, and missing modules."""
        sample = (
            "- group: prereqs\n"
            "  modules:\n"
            "  - id: mod_a # comment\n"
            "    settings:\n"
            "      set_values:\n"
            "      - name: 'key.one'\n"
            "        # inline comment with multibyte — ✓\n"
            '        value: "val one" # trailing comment\n'
            "      - name: 'key.two'\n"
            "        value: 'val #two' # trailing comment\n"
            "  - id: mod_b\n"
            "    settings:\n"
            "      set_values:\n"
            "      - name: other.key\n"
            "        value: other-val\n"
            "- group: next_group\n"
            "  modules:\n"
            "  - id: mod_c\n"
        )
        block_a = extract_module_block(sample, "mod_a")
        block_b = extract_module_block(sample, "mod_b")
        block_c = extract_module_block(sample, "mod_c")
        self.assertEqual({"key.one": "val one", "key.two": "val #two"}, parse_set_values(block_a))
        self.assertEqual({"other.key": "other-val"}, parse_set_values(block_b))
        self.assertNotIn("next_group", block_b)
        self.assertEqual("  - id: mod_c\n", block_c)
        self.assertEqual({}, parse_set_values(block_c))
        self.assertEqual({}, parse_set_values(""))
        with self.assertRaises(AssertionError):
            extract_module_block(sample, "missing_mod")

    def test_blueprint_xmc_app_helm_module_is_parseable(self) -> None:
        """Verifies extract_module_block and parse_set_values against the real blueprint."""
        with open(find_repo_file(BLUEPRINT_PATH), encoding="utf-8") as blueprint_file:
            block = extract_module_block(blueprint_file.read(), "xmc_app_helm")
        set_values = parse_set_values(block)
        self.assertEqual("true", set_values.get("essDeployment.enabled"))

    def test_blueprint_and_template_wire_postgres_settings(self) -> None:
        """Verifies CTK v2 blueprint and deployment template expose and forward PostgreSQL settings."""
        with open(find_repo_file(BLUEPRINT_PATH), encoding="utf-8") as blueprint_file:
            blueprint = blueprint_file.read()
        with open(find_repo_file(DEPLOYMENT_TEMPLATE_PATH), encoding="utf-8") as template_file:
            template = template_file.read()

        set_values = parse_set_values(extract_module_block(blueprint, "xmc_app_helm"))
        for var_pattern, helm_key, var_ref in POSTGRES_CTK_WIRING:
            with self.subTest(helm_key=helm_key):
                self.assertRegex(blueprint, re.compile(var_pattern, re.MULTILINE))
                self.assertRegex(template, re.compile(var_pattern, re.MULTILINE))
                self.assertEqual(var_ref, set_values.get(helm_key))

    def test_blueprint_wires_in_cluster_redis_fallback(self) -> None:
        """Verifies CTK v2 blueprint quotes ternary expressions and wires Redis settings."""
        with open(find_repo_file(BLUEPRINT_PATH), encoding="utf-8") as blueprint_file:
            blueprint = blueprint_file.read()
        with open(find_repo_file(DEPLOYMENT_TEMPLATE_PATH), encoding="utf-8") as template_file:
            template = template_file.read()

        if importlib.util.find_spec("yaml") is not None:
            import yaml

            self.assertIsInstance(yaml.safe_load(blueprint), dict)

        set_values = parse_set_values(extract_module_block(blueprint, "xmc_app_helm"))
        self.assertRegex(blueprint, re.compile(r"^  redis_in_cluster:\s*true\b", re.MULTILINE))
        self.assertRegex(blueprint, re.compile(r'^  redis_addr:\s*""', re.MULTILINE))
        self.assertRegex(blueprint, re.compile(r'^  redis_password:\s*""', re.MULTILINE))
        self.assertRegex(template, re.compile(r'^  redis_password:\s*""', re.MULTILINE))
        self.assertRegex(
            blueprint,
            re.compile(r"value:\s*'[^']*vars\.deploy_redis[^']*'", re.MULTILINE),
        )
        self.assertEqual(
            "$(!vars.deploy_redis && vars.redis_in_cluster)",
            set_values.get("redis.inCluster.enabled"),
        )
        self.assertEqual(
            '$(vars.deploy_redis ? format("%s:%s", redis.redis_host, redis.redis_port) : vars.redis_addr)',
            set_values.get("redisAddr"),
        )
        self.assertEqual(
            r'$(vars.deploy_redis ? redis.auth_string : replace(replace(vars.redis_password, "\\", "\\\\"), ",", "\\,"))',
            set_values.get("redisPassword"),
        )

    def test_blueprint_exposes_configurable_helm_release_name(self) -> None:
        """Verifies CTK v2 exposes helm_release_name while keeping the backward-compatible default."""
        with open(find_repo_file(BLUEPRINT_PATH), encoding="utf-8") as blueprint_file:
            blueprint = blueprint_file.read()
        with open(find_repo_file(DEPLOYMENT_TEMPLATE_PATH), encoding="utf-8") as template_file:
            template = template_file.read()

        self.assertRegex(
            blueprint,
            re.compile(
                r'^  helm_release_name:\s*"xmc-\$\(vars\.deployment_name\)-\$\(vars\.environment\)"',
                re.MULTILINE,
            ),
        )
        helm_block = extract_module_block(blueprint, "xmc_app_helm")
        self.assertRegex(
            helm_block,
            re.compile(r"^\s+release_name:\s*\$\(vars\.helm_release_name\)\s*$", re.MULTILINE),
        )
        self.assertNotIn(
            "release_name: xmc-$(vars.deployment_name)-$(vars.environment)", helm_block
        )

        cluster_block = extract_module_block(blueprint, "compute_cluster")
        self.assertRegex(
            cluster_block,
            re.compile(
                r"^\s+deployment_name:\s*xmc-\$\(vars\.deployment_name\)-\$\(vars\.environment\)\s*$",
                re.MULTILINE,
            ),
        )
        self.assertRegex(
            template,
            re.compile(r"^  #\s*helm_release_name:", re.MULTILINE),
        )


if __name__ == "__main__":
    unittest.main()
