import subprocess
import unittest

import yaml


def render(*flags):
    manifests = subprocess.check_output(
        ["helm", "template", "test", "charts/milvus-operator", "--namespace", "operator-test", *flags],
        text=True,
    )
    return {
        (obj["kind"], obj["metadata"]["name"]): obj
        for obj in yaml.safe_load_all(manifests)
        if obj
    }


class ConversionWebhookTest(unittest.TestCase):
    crd = ("CustomResourceDefinition", "milvuses.milvus.io")
    annotation = "cert-manager.io/inject-ca-from"
    service = "test-milvus-operator-webhook-service"

    def test_disabled_by_default(self):
        objects = render()
        self.assertEqual(objects[self.crd]["spec"]["conversion"], {"strategy": "None"})
        self.assertNotIn(("Service", self.service), objects)
        for (kind, name), obj in objects.items():
            if kind == "CustomResourceDefinition":
                self.assertNotIn(self.annotation, obj["metadata"].get("annotations", {}), name)

    def test_enabled(self):
        objects = render("--set", "enableWebhook=true")
        crd = objects[self.crd]
        conversion = crd["spec"]["conversion"]
        self.assertEqual(conversion["strategy"], "Webhook")
        ref = conversion["webhook"]["clientConfig"]["service"]
        self.assertEqual(ref["name"], self.service)
        self.assertEqual(ref["path"], "/convert")
        self.assertEqual(ref["namespace"], objects["Service", ref["name"]]["metadata"]["namespace"])
        cert = objects["Certificate", "test-milvus-operator-serving-cert"]["metadata"]
        self.assertEqual(crd["metadata"]["annotations"][self.annotation], f"{cert['namespace']}/{cert['name']}")


if __name__ == "__main__":
    unittest.main()
