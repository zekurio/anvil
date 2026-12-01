package search

import (
	"context"
	"errors"
	"math"
	"math/bits"
	"slices"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
)

func TestSearchQualityAndSizePolicy(t *testing.T) {
	for _, tc := range []struct {
		name            string
		target, savings float64
		force           bool
		crf             int
		skip, forced    bool
	}{
		{name: "highest passing CRF", target: 95, savings: 20, crf: 5},
		{name: "zero target", target: 0, savings: 20, crf: 10},
		{name: "quality impossible", target: 100, savings: 20, skip: true},
		{name: "size impossible", target: 95, savings: 90, skip: true},
		{name: "forced size boundary", target: 100, savings: 50, force: true, crf: 7, forced: true},
		{name: "forced quality when no size fits", target: 100, savings: 99, force: true, crf: 2, forced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := make(map[int]int)
			plan := domain.EncodePlan{CRFMin: 2, CRFMax: 10, Metric: domain.QualityMetricVMAF, Target: tc.target, MinSavingsPercent: tc.savings, ForceEncodeOnNoFit: tc.force}
			result, err := searchCRF(context.Background(), plan, false, func(_ context.Context, crf int) (domain.SearchCandidate, error) {
				calls[crf]++
				return domain.SearchCandidate{Score: 100 - float64(crf), EncodedPercent: 120 - 10*float64(crf)}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.CRF != tc.crf || result.SkipVideoEncode != tc.skip || (result.ForcedVideoEncodeReason != "") != tc.forced {
				t.Fatalf("result = %+v", result)
			}
			for crf, n := range calls {
				if n != 1 {
					t.Fatalf("CRF %d encoded %d times", crf, n)
				}
			}
			if len(calls) != len(result.Candidates) || result.RawOutput == "" {
				t.Fatal("candidate diagnostics missing")
			}
		})
	}
}

func TestSearchSingleCRFAndFailure(t *testing.T) {
	plan := domain.EncodePlan{CRFMin: 0, CRFMax: 0, Target: 95, Metric: domain.QualityMetricXPSNR, ForceEncodeOnNoFit: true}
	result, err := searchCRF(context.Background(), plan, false, func(context.Context, int) (domain.SearchCandidate, error) {
		return domain.SearchCandidate{Score: 96, EncodedPercent: 30}, nil
	})
	if err != nil || result.CRF != 0 || result.XPSNR != 96 || result.SkipVideoEncode {
		t.Fatalf("result = %+v, %v", result, err)
	}
	failure := errors.New("encoder failed")
	_, err = searchCRF(context.Background(), plan, false, func(context.Context, int) (domain.SearchCandidate, error) { return domain.SearchCandidate{}, failure })
	if !errors.Is(err, failure) {
		t.Fatalf("error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = searchCRF(ctx, plan, false, func(context.Context, int) (domain.SearchCandidate, error) {
		t.Fatal("measured after cancellation")
		return domain.SearchCandidate{}, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}

func TestSearchInterpolation(t *testing.T) {
	// Replay measured VMAF curves, not fitted values for unmeasured CRFs.
	// The animation cases come from adam's jobs on 2026-09-26 through 28.
	// Once a passing and a failing CRF bracket the edge, VMAF is interpolated
	// in log-loss space; Digimon and Clone Wars need a trial less for it.
	for _, tc := range []struct {
		name       string
		min, max   int
		target     float64
		scores     map[int]float64
		wantCRF    int
		wantTrials []int
	}{
		{
			name: "live action", min: 18, max: 40, target: 95,
			scores:  map[int]float64{40: 93.1287, 28: 94.5419, 24: 95.0986, 25: 94.9367},
			wantCRF: 24, wantTrials: []int{40, 28, 24, 25},
		},
		{
			name: "Futurama 1080p job 359884", min: 8, max: 28, target: 96,
			scores:  map[int]float64{28: 94.54327, 17: 97.32042, 22: 96.2511851, 23: 95.91688},
			wantCRF: 22, wantTrials: []int{28, 17, 23, 22},
		},
		{
			name: "Bleach 1080p job 359881", min: 8, max: 28, target: 96,
			scores:  map[int]float64{28: 89.02426, 17: 95.43452, 16: 95.77437, 11: 97.00215, 15: 96.1316787},
			wantCRF: 15, wantTrials: []int{28, 17, 16, 15},
		},
		{
			name: "Digimon 1080p job 359880", min: 8, max: 28, target: 96,
			scores:  map[int]float64{28: 92.74963, 17: 97.01366, 19: 96.53018, 23: 94.94793, 20: 96.2234396, 21: 95.87134},
			wantCRF: 20, wantTrials: []int{28, 17, 20, 21},
		},
		{
			name: "Clone Wars 720p job 359817", min: 8, max: 28, target: 96,
			scores:  map[int]float64{28: 88.0005171, 17: 97.2397506, 18: 96.7610888, 23: 92.4027239, 19: 96.1701996, 21: 94.6217645, 20: 95.4674427},
			wantCRF: 19, wantTrials: []int{28, 17, 19, 20},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := domain.EncodePlan{CRFMin: tc.min, CRFMax: tc.max, Target: tc.target, Metric: domain.QualityMetricVMAF}
			var trials []int
			result, err := searchCRF(context.Background(), plan, false, func(_ context.Context, crf int) (domain.SearchCandidate, error) {
				trials = append(trials, crf)
				score, ok := tc.scores[crf]
				if !ok {
					t.Fatalf("unmeasured CRF %d in trials %v", crf, trials)
				}
				return domain.SearchCandidate{Score: score, EncodedPercent: 40}, nil
			})
			if err != nil || result.SkipVideoEncode || result.CRF != tc.wantCRF || result.VMAF != tc.scores[tc.wantCRF] || !slices.Equal(trials, tc.wantTrials) {
				t.Fatalf("want CRF %d from trials %v, got %+v from %v, %v", tc.wantCRF, tc.wantTrials, result, trials, err)
			}
		})
	}
}

func TestSearchInterpolationMatchesSweep(t *testing.T) {
	for name, score := range map[string]func(int) float64{
		"linear":  func(crf int) float64 { return max(0, 100-float64(crf)) },
		"curved":  func(crf int) float64 { return max(0, 100-math.Pow(float64(crf)/8, 2)) },
		"plateau": func(crf int) float64 { return max(0, 100-float64(crf/8)*8) },
		"flat":    func(int) float64 { return 96 },
		"cliff": func(crf int) float64 {
			if crf < 40 {
				return 99 - float64(crf)/100
			}
			return 50 - float64(crf)/100
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, bounds := range [][2]int{{0, 0}, {8, 28}, {0, 63}, {0, 255}, {240, 255}} {
				minCRF, maxCRF := bounds[0], bounds[1]
				maxTrials := 1 + 2*bits.Len(uint(maxCRF-minCRF))
				for target := 0.0; target <= 100; target += 0.5 {
					want := -1
					for crf := minCRF; crf <= maxCRF; crf++ {
						if score(crf) >= target {
							want = crf
						}
					}
					plan := domain.EncodePlan{CRFMin: minCRF, CRFMax: maxCRF, Target: target, Metric: domain.QualityMetricVMAF}
					measured := make(map[int]bool)
					result, err := searchCRF(context.Background(), plan, false, func(_ context.Context, crf int) (domain.SearchCandidate, error) {
						if crf < minCRF || crf > maxCRF || measured[crf] {
							t.Fatalf("out-of-range or repeated CRF %d", crf)
						}
						measured[crf] = true
						return domain.SearchCandidate{Score: score(crf), EncodedPercent: 40}, nil
					})
					if err != nil || result.SkipVideoEncode != (want < 0) || (want >= 0 && result.CRF != want) || len(result.Candidates) > maxTrials {
						t.Fatalf("range %v target %v: want CRF %d within %d trials, got %+v, %v", bounds, target, want, maxTrials, result, err)
					}
					if want >= 0 && (!measured[want] || (want < maxCRF && !measured[want+1])) {
						t.Fatalf("range %v target %v: boundary at CRF %d not measured on both sides: %v", bounds, target, want, measured)
					}
				}
			}
		})
	}
}

func TestSampleWindows(t *testing.T) {
	windows, err := sampleWindows(3600, 0, 20*time.Second)
	if err != nil || len(windows) != 5 || windows[0].offset != 350 || windows[4].offset != 3230 {
		t.Fatalf("windows = %+v, %v", windows, err)
	}
	windows, err = sampleWindows(10, 20, 20*time.Second)
	if err != nil || len(windows) != 1 || windows[0].offset != 0 || windows[0].duration != 10 {
		t.Fatalf("short windows = %+v, %v", windows, err)
	}
	for _, duration := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if _, err := sampleWindows(duration, 0, 0); err == nil {
			t.Fatalf("accepted duration %v", duration)
		}
	}
}

func TestMetricLogsRequireCompleteMeasurements(t *testing.T) {
	score, err := parseVMAF([]byte(`{"frames":[{},{}],"pooled_metrics":{"vmaf":{"mean":95.5}}}`), 2)
	if err != nil || score != 95.5 {
		t.Fatalf("VMAF = %v, %v", score, err)
	}
	for _, data := range []string{`{}`, `{"frames":[{}],"pooled_metrics":{"vmaf":{"mean":95}}}`, `{"frames":[{},{}],"pooled_metrics":{"vmaf":{"mean":null}}}`} {
		if _, err := parseVMAF([]byte(data), 2); err == nil {
			t.Fatalf("accepted invalid VMAF log %s", data)
		}
	}
	score, err = parseXPSNR([]byte("n: 1 XPSNR y: 90\nXPSNR average, 2 frames  y: 42.1  u: 43.2  v: 39.9  (minimum: 39.9)\n"), 2)
	if err != nil || score != 39.9 {
		t.Fatalf("XPSNR = %v, %v", score, err)
	}
	score, err = parseXPSNR([]byte("XPSNR average, 2 frames  y: inf  u: inf  v: inf\n"), 2)
	if err != nil || score != 100 {
		t.Fatalf("identical XPSNR = %v, %v", score, err)
	}
	for _, data := range []string{"", "XPSNR average, 1 frames y: 50 u: 50 v: 50", "XPSNR average, 2 frames y: nan u: 50 v: 50", "XPSNR average, 2 frames y: 50"} {
		if _, err := parseXPSNR([]byte(data), 2); err == nil {
			t.Fatalf("accepted invalid XPSNR log %s", data)
		}
	}
}

func TestMetricPreservesReferencePrecision(t *testing.T) {
	for _, tc := range []struct {
		source string
		depth  int
		want   string
	}{
		{"yuv420p", 8, "yuv420p"}, {"yuv420p", 10, "yuv420p10le"}, {"yuv420p10le", 8, "yuv420p10le"},
		{"yuv422p12le", 10, "yuv422p12le"}, {"gbrp16le", 8, "yuv444p16le"},
	} {
		if got := metricPixelFormat(domain.EncodePlan{InputPixelFormat: tc.source, BitDepth: tc.depth}); got != tc.want {
			t.Fatalf("%s/%d: %s, want %s", tc.source, tc.depth, got, tc.want)
		}
	}
}

// linearCurve scores 100-CRF and shrinks 120-10*CRF percent, as the policy
// test does: quality falls and size shrinks as CRF rises.
func linearCurve(trials *[]int) func(context.Context, int) (domain.SearchCandidate, error) {
	return func(_ context.Context, crf int) (domain.SearchCandidate, error) {
		*trials = append(*trials, crf)
		return domain.SearchCandidate{Score: 100 - float64(crf), EncodedPercent: 120 - 10*float64(crf)}, nil
	}
}

func TestSearchPrunesCRFsThatCannotFitTheSize(t *testing.T) {
	for _, tc := range []struct {
		name        string
		plan        domain.EncodePlan
		wantTrials  []int
		wantCRF     int
		wantSkip    bool
		wantForcing bool
	}{
		{
			// CRF 10 is 20% of the source, above the 10% limit, so every
			// lower CRF is larger still.
			name:       "endpoint too large",
			plan:       domain.EncodePlan{CRFMin: 2, CRFMax: 10, Target: 95, MinSavingsPercent: 90},
			wantTrials: []int{10}, wantSkip: true,
		},
		{
			// CRF 6 fails the target and is too large (60% against 50%): no
			// CRF can meet both, and nothing lower is tried.
			name:       "failing and too large",
			plan:       domain.EncodePlan{CRFMin: 2, CRFMax: 10, Target: 95, MinSavingsPercent: 50, HasSearchHint: true, SearchHintCRF: 6},
			wantTrials: []int{6}, wantSkip: true,
		},
		{
			// CRF 2 passes but is 100%; the search goes on above it.
			name:       "passing but too large",
			plan:       domain.EncodePlan{CRFMin: 2, CRFMax: 10, Target: 93, MinSavingsPercent: 50, HasSearchHint: true, SearchHintCRF: 2},
			wantTrials: []int{2, 3, 7, 8}, wantCRF: 7,
		},
		{
			// A forced encode prunes nothing during the quality search,
			// and what that search measured bounds the size search: every
			// CRF is too large, so no size trial is added.
			name:       "forced reuses the measured size edge",
			plan:       domain.EncodePlan{CRFMin: 2, CRFMax: 10, Target: 100, MinSavingsPercent: 90, ForceEncodeOnNoFit: true},
			wantTrials: []int{10, 5, 2}, wantCRF: 2, wantForcing: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.plan.Metric = domain.QualityMetricVMAF
			var trials []int
			result, err := searchCRF(context.Background(), tc.plan, false, linearCurve(&trials))
			if err != nil || !slices.Equal(trials, tc.wantTrials) || result.SkipVideoEncode != tc.wantSkip || (result.ForcedVideoEncodeReason != "") != tc.wantForcing || (!tc.wantSkip && result.CRF != tc.wantCRF) {
				t.Fatalf("want CRF %d from trials %v, got %+v from %v, %v", tc.wantCRF, tc.wantTrials, result, trials, err)
			}
		})
	}
}

func TestForcedChoiceSkipsTheSizeSearchWhenTheHighestCRFIsTooLarge(t *testing.T) {
	plan := domain.EncodePlan{CRFMin: 2, CRFMax: 10, Metric: domain.QualityMetricVMAF, Target: 100, MinSavingsPercent: 90, ForceEncodeOnNoFit: true}
	var trials []int
	s := &crfSearch{plan: plan, measure: linearCurve(&trials), measured: make(map[int]domain.SearchCandidate)}
	if _, err := s.evaluate(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	chosen, err := s.forcedChoice(context.Background(), 10)
	if err != nil || !slices.Equal(trials, []int{10, 2}) || chosen.CRF != 2 {
		t.Fatalf("chose %+v from %v, %v", chosen, trials, err)
	}
}

func TestSearchWarmStartHint(t *testing.T) {
	// Score 100-CRF against a target of 79.5 puts the edge at CRF 20.
	for _, tc := range []struct {
		name       string
		hint       int
		screened   bool
		wantTrials []int
	}{
		{name: "exact hit", hint: 20, wantTrials: []int{20, 21}},
		{name: "one too low", hint: 19, wantTrials: []int{19, 20, 21}},
		{name: "one too high", hint: 21, wantTrials: []int{21, 20}},
		// Two probes, then estimates from the two measurements they leave.
		{name: "far off", hint: 30, wantTrials: []int{30, 29, 20, 21}},
		{name: "outside the range", hint: 60, wantTrials: []int{40, 28, 20, 21}},
		{name: "screened tries the highest CRF first", hint: 20, screened: true, wantTrials: []int{40, 20, 21}},
		{name: "screened hint at the highest CRF", hint: 40, screened: true, wantTrials: []int{40, 39, 20, 21}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := domain.EncodePlan{CRFMin: 18, CRFMax: 40, Metric: domain.QualityMetricXPSNR, Target: 79.5, HasSearchHint: true, SearchHintCRF: tc.hint}
			var trials []int
			result, err := searchCRF(context.Background(), plan, tc.screened, func(_ context.Context, crf int) (domain.SearchCandidate, error) {
				trials = append(trials, crf)
				return domain.SearchCandidate{Score: 100 - float64(crf), EncodedPercent: 40}, nil
			})
			if err != nil || result.CRF != 20 || !slices.Equal(trials, tc.wantTrials) {
				t.Fatalf("want CRF 20 from trials %v, got %+v from %v, %v", tc.wantTrials, result, trials, err)
			}
		})
	}
}

// A hint never changes the result, only the trials, and adds at most two of
// them to the bound of a search without one.
func TestSearchWithHintsMatchesSweep(t *testing.T) {
	curves := map[string]func(int) float64{
		"linear":  func(crf int) float64 { return max(0, 100-float64(crf)) },
		"curved":  func(crf int) float64 { return max(0, 100-math.Pow(float64(crf)/8, 2)) },
		"plateau": func(crf int) float64 { return max(0, 100-float64(crf/8)*8) },
		"flat":    func(int) float64 { return 96 },
	}
	for name, score := range curves {
		t.Run(name, func(t *testing.T) {
			for _, bounds := range [][2]int{{0, 0}, {8, 28}, {0, 63}} {
				minCRF, maxCRF := bounds[0], bounds[1]
				maxTrials := 1 + maxHintTrials + 2*bits.Len(uint(maxCRF-minCRF))
				for target := 0.0; target <= 100; target += 2.5 {
					want := -1
					for crf := minCRF; crf <= maxCRF; crf++ {
						if score(crf) >= target {
							want = crf
						}
					}
					for hint := minCRF - 1; hint <= maxCRF+1; hint++ {
						for _, screened := range []bool{false, true} {
							plan := domain.EncodePlan{CRFMin: minCRF, CRFMax: maxCRF, Target: target, Metric: domain.QualityMetricVMAF, HasSearchHint: true, SearchHintCRF: hint}
							measured := make(map[int]bool)
							result, err := searchCRF(context.Background(), plan, screened, func(_ context.Context, crf int) (domain.SearchCandidate, error) {
								if crf < minCRF || crf > maxCRF || measured[crf] {
									t.Fatalf("out-of-range or repeated CRF %d", crf)
								}
								measured[crf] = true
								return domain.SearchCandidate{Score: score(crf), EncodedPercent: 40}, nil
							})
							if err != nil || result.SkipVideoEncode != (want < 0) || (want >= 0 && result.CRF != want) || len(result.Candidates) > maxTrials {
								t.Fatalf("range %v target %v hint %d: want CRF %d within %d trials, got %+v, %v", bounds, target, hint, want, maxTrials, result, err)
							}
						}
					}
				}
			}
		})
	}
}

func TestInterpolateCRFInLogLossSpace(t *testing.T) {
	a := domain.SearchCandidate{CRF: 20, Score: 99}
	b := domain.SearchCandidate{CRF: 30, Score: 90}
	// Loss 1 at CRF 20 and 10 at CRF 30: a loss of sqrt(10) lies half way
	// on the log scale, where a straight line would put it at CRF 26.9.
	estimate, ok := interpolateCRF(domain.QualityMetricVMAF, a, b, 100-math.Sqrt(10), true)
	if !ok || math.Abs(estimate-25) > 1e-9 {
		t.Fatalf("log-loss estimate = %v, %v", estimate, ok)
	}
	for _, tc := range []struct {
		name      string
		metric    domain.QualityMetric
		a, b      domain.SearchCandidate
		target    float64
		bracketed bool
	}{
		{"xpsnr stays linear", domain.QualityMetricXPSNR, a, b, 94.5, true},
		{"extrapolation stays linear", domain.QualityMetricVMAF, a, b, 94.5, false},
		{"a perfect score has no log", domain.QualityMetricVMAF, domain.SearchCandidate{CRF: 20, Score: 100}, domain.SearchCandidate{CRF: 30, Score: 89}, 94.5, true},
		{"a perfect target has no log", domain.QualityMetricVMAF, domain.SearchCandidate{CRF: 20, Score: 100}, domain.SearchCandidate{CRF: 30, Score: 89}, 100, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := interpolateCRF(tc.metric, tc.a, tc.b, tc.target, tc.bracketed)
			want := float64(tc.a.CRF) + (tc.a.Score-tc.target)*float64(tc.b.CRF-tc.a.CRF)/(tc.a.Score-tc.b.Score)
			if !ok || math.Abs(got-want) > 1e-9 {
				t.Fatalf("estimate = %v, %v; want linear %v", got, ok, want)
			}
		})
	}
	for _, pair := range [][2]domain.SearchCandidate{
		{{CRF: 20, Score: 95}, {CRF: 30, Score: 95}},
		{{CRF: 20, Score: 90}, {CRF: 30, Score: 95}},
		{{CRF: 20, Score: math.NaN()}, {CRF: 30, Score: 95}},
	} {
		if _, ok := interpolateCRF(domain.QualityMetricVMAF, pair[0], pair[1], 94, true); ok {
			t.Fatalf("estimated from %+v", pair)
		}
	}
}
