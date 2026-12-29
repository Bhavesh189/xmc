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
import os
import re
import shutil
import subprocess
import tempfile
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

    def test_xmc_cert_manager_domains_use_hcl_interpolation(self) -> None:
        """Verifies xmc_cert_manager domains use ${vars.*} inside $(concat(...)), not literal $(vars.*).

        Inside a CTK $(concat([...])) expression, nested "$(vars.environment)" is treated as a
        plain string literal by gcluster create, breaking TLS certificates on every environment.
        When gcluster is available, also expands the blueprint for flag off and flag on.
        """
        blueprint_path = find_repo_file(BLUEPRINT_PATH)
        with open(blueprint_path, encoding="utf-8") as handle:
            blueprint = handle.read()

        cert_block = extract_module_block(blueprint, "xmc_cert_manager")
        domains_match = re.search(
            r"^\s+domains:\s*'(\$\(concat\(.*?\)\))'",
            cert_block,
            re.MULTILINE | re.DOTALL,
        )
        self.assertIsNotNone(domains_match, f"domains concat expression missing in:\n{cert_block}")
        assert domains_match is not None
        expr = domains_match.group(1)

        # No nested $(vars.*) inside the outer $(concat(...)) expression.
        self.assertNotIn("$(vars.", expr[2:])
        for expected in (
            '"${vars.environment}.${vars.domain_name}"',
            '"api.${vars.environment}.${vars.domain_name}"',
            '"grpc.${vars.environment}.${vars.domain_name}"',
            'vars.gateway_metrics_ingest_enabled ? ["metrics-ingest.${vars.environment}.${vars.domain_name}"] : []',
        ):
            self.assertIn(expected, expr)

        gcluster = shutil.which("gcluster")
        if gcluster is None:
            local_bin = os.path.join(
                os.path.dirname(os.path.dirname(os.path.dirname(blueprint_path))),
                "cluster-toolkit",
                "gcluster",
            )
            if os.path.isfile(local_bin) and os.access(local_bin, os.X_OK):
                gcluster = local_bin
        if gcluster is None:
            return

        repo_root = os.path.dirname(os.path.dirname(os.path.dirname(blueprint_path)))
        for flag_val in ("false", "true"):
            with self.subTest(gateway_metrics_ingest_enabled=flag_val):
                with tempfile.TemporaryDirectory() as tmpdir:
                    out_dir = os.path.join(tmpdir, "out")
                    proc = subprocess.run(
                        [
                            gcluster,
                            "create",
                            blueprint_path,
                            "--out",
                            out_dir,
                            "--force",
                            "-w",
                            f"project_id=test-proj,region=us-central1,zone=us-central1-a,"
                            f"environment=dev,domain_name=example.com,"
                            f"gateway_metrics_ingest_enabled={flag_val}",
                        ],
                        cwd=repo_root,
                        capture_output=True,
                        text=True,
                        check=False,
                    )
                    self.assertEqual(proc.returncode, 0, f"gcluster create failed: {proc.stderr}")
                    with open(
                        os.path.join(out_dir, "primary", "main.tf"), encoding="utf-8"
                    ) as tf_h:
                        main_tf = tf_h.read()
                    self.assertNotIn("$(vars.", main_tf)
                    self.assertIn("${var.environment}.${var.domain_name}", main_tf)
                    self.assertIn("api.${var.environment}.${var.domain_name}", main_tf)
                    self.assertIn("grpc.${var.environment}.${var.domain_name}", main_tf)
                    self.assertIn("metrics-ingest.${var.environment}.${var.domain_name}", main_tf)


if __name__ == "__main__":
    unittest.main()
