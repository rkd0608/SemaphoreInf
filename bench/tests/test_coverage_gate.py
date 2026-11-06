"""A low package or missing evidence must not hide behind high aggregate coverage."""

import pytest

from tools.check_go_coverage import PREFIX, check


def profile(*rows):
    return "mode: atomic\n" + "\n".join(
        f"{PREFIX}{package}/file.go:1.1,2.1 {count} {hits}" for package, count, hits in rows
    )


def test_package_floors_do_not_use_aggregate():
    data = profile(
        ("admission", 1000, 1),
        ("directory", 1000, 1),
        ("placement", 84, 1),
        ("placement", 16, 0),
    )
    assert check(data) == ["placement: 84/100 statements; minimum 85%"]


def test_exact_threshold_and_generated_exclusion():
    data = profile(
        ("admission", 75, 1),
        ("admission", 25, 0),
        ("directory", 85, 1),
        ("directory", 15, 0),
        ("placement", 85, 1),
        ("placement", 15, 0),
        ("protocol/sessionpb", 1000, 0),
    )
    assert not check(data)
    assert check(data.replace(" 85 1", " 85 0"))


def test_missing_evidence_is_not_a_pass():
    assert len(check("mode: atomic\n")) == 3
    for bad in ["", "mode: ignored", "mode: atomic\nbroken", profile(("directory", -1, 0))]:
        with pytest.raises(ValueError):
            check(bad)
