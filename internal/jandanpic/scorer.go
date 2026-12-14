// Package jandanpic implements the Jandan pic crawling, scoring, queueing, and publishing pipeline.
package jandanpic

import "github.com/mookrs/fanbot/internal/jandan"

// Scorer decides whether a scraped Jandan Entry meets the threshold to enter the candidate pool
// and computes its ranking score for Batch selection.
type Scorer interface {
	Accept(entry jandan.Entry) bool
	Score(entry jandan.Entry) int
}

// ThresholdScorer mirrors the legacy fanbot admission rule:
// accept iff len(PictureURLs) > 0, OO >= MinOO, and XX*XXWeight <= OO,
// and ranks Entries by OO - XX*XXWeight.
type ThresholdScorer struct {
	MinOO    int
	XXWeight int
}

// NewThresholdScorer creates a ThresholdScorer with the given thresholds.
func NewThresholdScorer(minOO, xxWeight int) ThresholdScorer {
	return ThresholdScorer{
		MinOO:    minOO,
		XXWeight: xxWeight,
	}
}

// Accept reports whether entry satisfies the score thresholds.
func (s ThresholdScorer) Accept(entry jandan.Entry) bool {
	if len(entry.PictureURLs) == 0 {
		return false
	}
	if entry.OO < s.MinOO {
		return false
	}
	if entry.XX*s.XXWeight > entry.OO {
		return false
	}
	return true
}

// Score computes the ranking score used to pick Top-N Entries in each Batch.
func (s ThresholdScorer) Score(entry jandan.Entry) int {
	return entry.OO - entry.XX*s.XXWeight
}
