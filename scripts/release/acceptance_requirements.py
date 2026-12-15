"""Shared evidence requirements for release acceptance."""

PERF_WORKLOAD = {"samples_per_endpoint": 200, "concurrency": 4}


def rollback_cases_mapped(criterion):
    cases = criterion.get("rollback_checks")
    checks = criterion["checks"]
    return (isinstance(cases, dict) and set(cases) == {"F2", "F3", "F4"}
            and all(isinstance(mapped, list) and mapped and all(check in checks for check in mapped)
                    for mapped in cases.values()))
