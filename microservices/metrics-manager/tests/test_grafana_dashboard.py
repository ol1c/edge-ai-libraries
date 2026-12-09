# SPDX-FileCopyrightText: (C) 2026 Intel Corporation
# SPDX-License-Identifier: Apache-2.0

"""Guard the Grafana dashboard's contract with the eleven TUI charts."""

import json
import logging
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent
DASHBOARDS = ROOT / "dashboards"
DATASOURCE = {"type": "prometheus", "uid": "${datasource}"}
UNITS = {"%": "percent", "\u00b0C": "celsius", "MiB/s": "suffix:MiB/s"}


class TestGrafanaDashboard(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.dashboard = json.loads((DASHBOARDS / "metrics-manager-dashboard.json").read_text())
        cls.charts = json.loads((ROOT / "native/packaging/etc/tui-charts.json").read_text())[
            "charts"
        ]

    def test_chart_contract(self):
        panels = self.dashboard["panels"]
        self.assertEqual(len(panels), 11)
        self.assertEqual(len(panels), len(self.charts))
        self.assertEqual(len({panel["id"] for panel in panels}), len(panels))
        for panel, chart in zip(panels, self.charts, strict=True):
            with self.subTest(metric=chart["metric"]):
                self.assertEqual(panel["type"], "timeseries")
                self.assertNotIn("repeat", panel)
                self.assertEqual(panel["title"], chart["title"])
                self.assertEqual(panel["description"], f"TUI: {chart['metric']}")
                defaults = panel["fieldConfig"]["defaults"]
                self.assertEqual(defaults["unit"], UNITS[chart["unit"]])
                for bound in ("min", "max"):
                    self.assertEqual(defaults.get(bound), chart.get(bound))
                self.assertIs(defaults["custom"]["spanNulls"], False)
                self.assertEqual(defaults["noValue"], "No data")

    def test_portable_metadata(self):
        self.assertIsNone(self.dashboard["id"])
        self.assertEqual(self.dashboard["uid"], "metrics-manager-overview")
        self.assertEqual(self.dashboard["tags"], ["metrics-manager"])
        self.assertEqual(self.dashboard["time"], {"from": "now-5m", "to": "now"})
        self.assertEqual(self.dashboard["refresh"], "5s")
        self.assertIn("5s", self.dashboard["timepicker"]["refresh_intervals"])
        text = json.dumps(self.dashboard)
        for forbidden in ("__inputs", "DS_PROMETHEUS", "localhost", "host.docker.internal"):
            self.assertNotIn(forbidden, text)
        self.assertIsNone(re.search(r"\b(?:\d{1,3}\.){3}\d{1,3}\b", text))
        license_text = (DASHBOARDS / "metrics-manager-dashboard.json.license").read_text()
        self.assertIn("SPDX-License-Identifier: Apache-2.0", license_text)
        self.assertIn("SPDX-FileCopyrightText:", license_text)

    def test_variables_and_queries(self):
        variables = {item["name"]: item for item in self.dashboard["templating"]["list"]}
        self.assertEqual(
            set(variables),
            {"datasource", "job", "host", "instance", "gpu", "interface", "mountpoint", "disk"},
        )
        self.assertEqual(variables["datasource"]["query"], "prometheus")
        self.assertEqual(variables["job"]["current"]["value"], "metrics-manager")
        self.assertIs(variables["host"]["multi"], False)
        self.assertIs(variables["host"]["includeAll"], True)
        self.assertEqual(variables["host"]["allValue"], ".*")
        self.assertEqual(variables["host"]["current"], {"text": "All", "value": "$__all"})
        self.assertEqual(variables["host"]["refresh"], 2)
        for name, variable in variables.items():
            if name != "datasource":
                self.assertEqual(variable["datasource"], DATASOURCE)
            if name not in ("datasource", "job", "host"):
                self.assertIs(variable["multi"], True)
                self.assertIs(variable["includeAll"], True)
                self.assertEqual(variable["allValue"], ".*")
        for panel in self.dashboard["panels"]:
            self.assertEqual(panel["datasource"], DATASOURCE)
            self.assertEqual(len(panel["targets"]), 1)
            target = panel["targets"][0]
            self.assertEqual(target["datasource"], DATASOURCE)
            self.assertIn("{{instance}}", target["legendFormat"])
            expression = target["expr"]
            self.assertNotIn("vector(0)", expression)
            selectors = re.findall(r"\{([^}]+)\}", expression)
            self.assertTrue(selectors)
            for selector in selectors:
                for name in ("job", "host", "instance"):
                    self.assertIn(f'{name}=~"${name}"', selector)
            if "rate(" in expression:
                self.assertIn("[$__rate_interval]", expression)
                self.assertIn("/ 2^20", expression)
                self.assertIn("time() - timestamp(", expression)
            else:
                self.assertIn("[10s]", expression)

    def test_metric_semantics(self):
        expressions = {
            panel["description"]: panel["targets"][0]["expr"] for panel in self.dashboard["panels"]
        }
        cpu = expressions["TUI: cpu.totalPercent"]
        self.assertTrue(cpu.startswith("clamp(100 - last_over_time(cpu_usage_idle{"))
        self.assertIn('cpu="cpu-total"', cpu)
        self.assertTrue(cpu.endswith(", 0, 100)"))
        gpu = expressions["TUI: gpu.utilizationPercent"]
        self.assertTrue(gpu.startswith("max without (engine, type) ("))
        space = expressions["TUI: storage.usedPercent"]
        self.assertIn(" and (last_over_time(disk_total{", space)
        self.assertTrue(space.endswith(" > 0)"))

    def test_metric_names_match_tui_fixtures(self):
        fixture_text = "\n".join(
            path.read_text() for path in (ROOT / "native/internal/tui").glob("*_test.go")
        )
        for panel in self.dashboard["panels"]:
            for metric in re.findall(
                r"\b([a-zA-Z_:][a-zA-Z0-9_:]*)\{", panel["targets"][0]["expr"]
            ):
                with self.subTest(metric=metric):
                    if re.search(rf"\b{re.escape(metric)}\b", fixture_text):
                        continue
                    prefix, field = metric.split("_", 1)
                    self.assertIn(prefix, {"net", "disk", "diskio"}, metric)
                    fixture = "network_test.go" if prefix == "net" else "storage_test.go"
                    text = (ROOT / "native/internal/tui" / fixture).read_text()
                    self.assertIn(f'"{field}":', text, metric)
                    if prefix == "net":
                        self.assertIn('Name: "net_" + field', text)
                    else:
                        self.assertIn(f'"{prefix}": {{', text)
                        self.assertIn('Name: kind + "_" + field', text)

    def test_readme_dashboard_links(self):
        readme = (ROOT / "README.md").read_text()
        section = readme.split("## Grafana dashboard", 1)[1].split("## Project Structure", 1)[0]
        for relative in re.findall(r"\]\(\./([^)]+)\)", section):
            self.assertTrue((ROOT / relative).is_file(), relative)
        self.assertIn("Grafana 11.6.0", section)
        self.assertIn("Prometheus 2.53.5", section)

    def test_provisioning_and_scrape(self):
        source = yaml.safe_load(
            (DASHBOARDS / "provisioning/datasources/prometheus.yaml").read_text()
        )
        self.assertEqual(source["apiVersion"], 1)
        source = source["datasources"][0]
        self.assertEqual(source["type"], "prometheus")
        self.assertEqual(source["url"], "http://prometheus:9090")
        self.assertEqual(source["jsonData"]["timeInterval"], "1s")
        provider = yaml.safe_load(
            (DASHBOARDS / "provisioning/dashboards/metrics-manager.yaml").read_text()
        )["providers"][0]
        self.assertEqual(provider["folder"], "Metrics Manager")
        self.assertEqual(provider["options"]["path"], "/var/lib/grafana/dashboards/metrics-manager")
        self.assertIs(provider["allowUiUpdates"], False)
        self.assertIs(provider["disableDeletion"], True)
        job = yaml.safe_load((DASHBOARDS / "prometheus-scrape-job.yml").read_text())[0]
        self.assertEqual(job["job_name"], "metrics-manager")
        self.assertEqual(job["scrape_interval"], source["jsonData"]["timeInterval"])
        self.assertEqual(job["scrape_timeout"], "1s")
        self.assertIs(job["honor_timestamps"], True)
        self.assertIs(job["track_timestamps_staleness"], True)
        self.assertEqual(job["static_configs"][0]["targets"], ["metrics-manager:9273"])
        validation = yaml.safe_load((DASHBOARDS / "prometheus-compose-validation.yml").read_text())
        self.assertEqual(validation["scrape_configs"], [job])

    def test_promql_with_promtool(self):
        configured = os.environ.get("PROMTOOL_COMMAND")
        executable = shutil.which("promtool")
        if configured:
            command = json.loads(configured)
            self.assertIsInstance(command, list)
            self.assertTrue(command)
            self.assertTrue(all(isinstance(argument, str) for argument in command))
        elif executable:
            command = [executable]
        else:
            self.skipTest("Install promtool or set PROMTOOL_COMMAND to a JSON command array")

        expressions = []
        for panel in self.dashboard["panels"]:
            expression = panel["targets"][0]["expr"].replace("$__rate_interval", "4s")
            for name in ("job", "host", "instance", "gpu", "interface", "mountpoint", "disk"):
                value = {"job": "metrics-manager", "host": "itest"}.get(name, ".*")
                expression = expression.replace(f"${name}", value)
            expressions.append(expression)

        base = {"job": "metrics-manager", "host": "itest", "instance": "test:9273"}

        def series_name(metric, **labels):
            combined = base | labels
            selector = ",".join(f'{name}="{value}"' for name, value in sorted(combined.items()))
            return f"{metric}{{{selector}}}"

        samples = [
            ("cpu_usage_idle", {"cpu": "cpu-total"}, "75+0x20", 25),
            ("mem_used_percent", {}, "40+0x20", 40),
            ("temp_temp", {"sensor": "coretemp_package_id_0"}, "60+0x20", 60),
            (
                "gpu_engine_usage_usage",
                {"gpu_id": "0", "driver": "i915", "engine": "render", "type": "render"},
                "30+0x20",
                None,
            ),
            (
                "gpu_engine_usage_usage",
                {"gpu_id": "0", "driver": "i915", "engine": "compute", "type": "compute"},
                "70+0x20",
                None,
            ),
            (
                "gpu_engine_usage_usage",
                {"gpu_id": "1", "driver": "xe", "engine": "render", "type": "render"},
                "20+0x20",
                None,
            ),
            ("gpu_temperature_temperature_c", {"gpu_id": "0"}, "55+0x20", 55),
            ("npu_utilization", {}, "15+0x20", 15),
            ("net_bytes_recv", {"interface": "eth0"}, "0+1048576x20", 1),
            ("net_bytes_sent", {"interface": "eth0"}, "0+2097152x20", 2),
            ("disk_used_percent", {"path": "/", "device": "sda", "fstype": "ext4"}, "50+0x20", 50),
            ("diskio_read_bytes", {"name": "sda", "serial": "abc"}, "0+3145728x20", 3),
            ("diskio_write_bytes", {"name": "sda", "serial": "abc"}, "0+4194304x20", 4),
        ]
        inputs = [
            {"series": series_name(metric, **labels), "values": values}
            for metric, labels, values, _ in samples
        ]
        inputs.append(
            {
                "series": series_name("disk_total", path="/", device="sda", fstype="ext4"),
                "values": "1000+0x20",
            }
        )
        expected = [
            {"labels": series_name("", **labels), "value": value}
            for _, labels, _, value in samples
            if value is not None
        ]
        expected.insert(
            3,
            [
                {"labels": series_name("", gpu_id="0", driver="i915"), "value": 70},
                {"labels": series_name("", gpu_id="1", driver="xe"), "value": 20},
            ],
        )
        for index in (1, 2, 4, 5, 8):
            metric = (
                "mem_used_percent",
                "temp_temp",
                "gpu_temperature_temperature_c",
                "npu_utilization",
                "disk_used_percent",
            )[(1, 2, 4, 5, 8).index(index)]
            expected[index]["labels"] = metric + expected[index]["labels"]
        evaluations = [
            {
                "expr": expression,
                "eval_time": "10s",
                "exp_samples": result if isinstance(result, list) else [result],
            }
            for expression, result in zip(expressions, expected, strict=True)
        ]
        evaluations.append(
            {
                "expr": expressions[6].split(" and ")[0],
                "eval_time": "10s",
                "exp_samples": [expected[6]],
            }
        )
        evaluations.append(
            {
                "expr": expressions[6].split(" and ")[1],
                "eval_time": "10s",
                "exp_samples": [{"labels": series_name("", interface="eth0"), "value": 0}],
            }
        )
        evaluations.extend(
            {"expr": expression, "eval_time": "31s", "exp_samples": []}
            for expression in expressions
        )
        tests = [{"interval": "1s", "input_series": inputs, "promql_expr_test": evaluations}]
        tests.append(
            {
                "interval": "1s",
                "input_series": [
                    {
                        "series": series_name("net_bytes_recv", interface="eth0"),
                        "values": "0 1048576 2097152 0 1048576 2097152 3145728",
                    }
                ],
                "promql_expr_test": [
                    {
                        "expr": expressions[6],
                        "eval_time": "6s",
                        "exp_samples": [
                            {"labels": series_name("", interface="eth0"), "value": 0.75}
                        ],
                    }
                ],
            }
        )
        for capacity in (None, "0+0x20", "-1+0x20"):
            inputs = [{"series": series_name("disk_used_percent", path="/"), "values": "50+0x20"}]
            if capacity is not None:
                inputs.append({"series": series_name("disk_total", path="/"), "values": capacity})
            tests.append(
                {
                    "interval": "1s",
                    "input_series": inputs,
                    "promql_expr_test": [
                        {"expr": expressions[8], "eval_time": "10s", "exp_samples": []}
                    ],
                }
            )

        with tempfile.TemporaryDirectory(
            prefix="grafana-promtool-", dir=ROOT / "tests"
        ) as directory:
            Path(directory).chmod(0o755)
            rules = Path(directory) / "rules.yaml"
            rules.write_text(
                yaml.safe_dump(
                    {
                        "groups": [
                            {
                                "name": "dashboard",
                                "rules": [
                                    {"record": f"dashboard:panel_{index}", "expr": expression}
                                    for index, expression in enumerate(expressions)
                                ],
                            }
                        ]
                    }
                )
            )
            suite = Path(directory) / "tests.yaml"
            suite.write_text(
                yaml.safe_dump(
                    {"rule_files": [str(rules)], "evaluation_interval": "1s", "tests": tests}
                )
            )
            for arguments in (("check", "rules", str(rules)), ("test", "rules", str(suite))):
                with subprocess.Popen(
                    command + list(arguments),
                    stdout=subprocess.PIPE,
                    stderr=subprocess.STDOUT,
                    text=True,
                ) as process:
                    for line in process.stdout:
                        logging.getLogger(__name__).info("promtool: %s", line.rstrip())
                    self.assertEqual(
                        process.wait(), 0, f"promtool {' '.join(arguments[:2])} failed"
                    )


if __name__ == "__main__":
    unittest.main()
