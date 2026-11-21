"""The staging relay gets its TLS certificate from Let's Encrypt, never an exportable ACM one."""

from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]


def test_relay_bootstrap_issues_from_lets_encrypt():
    script = (ROOT / "infra/staging/turn-bootstrap.sh").read_text()
    issue = 'acme-certificate --hostname "$TURN_HOSTNAME" --route53-zone-id "$TURN_ZONE_ID"'
    assert issue in script and "TURN_ZONE_ID; do" in script
    assert "export-certificate" not in script and "TURN_CERTIFICATE_ARN" not in script
    # The issued pair is checked before the relay uses it.
    assert "openssl verify -verify_hostname" in script and "cmp -s" in script


def test_boot_and_terraform_agree_on_the_zone_setting():
    boot = (ROOT / "infra/validation/staging_boot.py").read_text()
    outputs = (ROOT / "infra/terraform/modules/staging-turn/outputs.tf").read_text()
    module = (ROOT / "infra/terraform/modules/staging-turn/main.tf").read_text()
    assert '"TURN_ZONE_ID": relay["zone_id"]' in boot and "certificate_arn" not in boot
    assert "zone_id         = var.public_zone_id" in outputs and "certificate_arn" not in outputs
    assert "aws_acm_certificate" not in module and "acm:ExportCertificate" not in module
