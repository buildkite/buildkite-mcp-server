The `no_markers_control` job failed because the unit test `TestRateLimiterWindowReset` (`window_test.go:63`) failed: after the 60-second window rolled over it expected `remaining=10` but got 0, because the stale bucket timestamp `1796700000` was not evicted, so the old window's usage carried into the new one.

The roughly 150 lines of post-test summary after the failure are noise. This job emits no program status records; that is expected for this control, so the evidence comes from the log alone.
