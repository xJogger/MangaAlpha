package bangumi

// INVARIANT(§5.10)

import "strings"

const (
	ConformalNumBuckets = 12

	ConformalAuthorVerified   = 0 // verified matching author
	ConformalAuthorNoneOrWeak = 1 // no/weak author hint
	ConformalAuthorSoft       = 2 // soft/unverified author hint

	ConformalLenLong  = 0 // >= 5 effective syllables
	ConformalLenShort = 1 // <= 4 effective syllables

	ConformalRecallLexical      = 0 // lexical / exact / prefix / FTS / author recall
	ConformalRecallCrossLingual = 1 // cross-lingual phonetic / bi-encoder recall

	conformalMarginRef = 0.15
)

type microV3Conformal struct {
	beta   float32
	matchQ [ConformalNumBuckets]float32
	ambigQ [ConformalNumBuckets]float32
}

// MondrianConformalBucket maps (authorState in 0..2, lenBucket in 0..1, recallBucket in 0..1)
// to one of the 12 homogeneous Mondrian conformal calibration buckets (0..11).
func MondrianConformalBucket(authorState, lenBucket, recallBucket int) int {
	if authorState < 0 {
		authorState = 0
	} else if authorState > 2 {
		authorState = 2
	}
	if lenBucket < 0 {
		lenBucket = 0
	} else if lenBucket > 1 {
		lenBucket = 1
	}
	if recallBucket < 0 {
		recallBucket = 0
	} else if recallBucket > 1 {
		recallBucket = 1
	}
	return authorState*4 + lenBucket*2 + recallBucket
}

// HasConformal reports whether the loaded MASM v3 engine carries a calibrated
// 12-bucket Mondrian conformal quantile table.
func (e *MicroEngine) HasConformal() bool {
	return e != nil && e.version >= masmVersionV3 && e.v3Conf != nil
}

// EvaluateMondrianConformal evaluates the calibrated Mondrian non-conformity score
// s = (1 - p1) + beta * max(0, 0.15 - (p1 - p2)) against the bucket's match/ambiguous
// quantiles. Returns used=false when conformal calibration is absent or bucket is invalid.
func (e *MicroEngine) EvaluateMondrianConformal(bucket int, p1, p2 float64) (decision string, score float64, used bool) {
	if !e.HasConformal() || bucket < 0 || bucket >= ConformalNumBuckets {
		return "", 0, false
	}
	p1 = clampFloat64(p1, 0.0, 1.0)
	p2 = clampFloat64(p2, 0.0, 1.0)
	marginPen := conformalMarginRef - (p1 - p2)
	if marginPen < 0 {
		marginPen = 0
	}
	score = (1.0 - p1) + float64(e.v3Conf.beta)*marginPen
	if score <= float64(e.v3Conf.matchQ[bucket]) {
		return MatchDecisionMatched, score, true
	}
	if score <= float64(e.v3Conf.ambigQ[bucket]) {
		return MatchDecisionAmbiguous, score, true
	}
	return MatchDecisionUnmatched, score, true
}

func computeConformalBucketForCandidate(query ParsedQuery, m headBCandidateMetrics) int {
	authorState := ConformalAuthorNoneOrWeak
	if m.authorMatched {
		authorState = ConformalAuthorVerified
	} else if len(query.Authors) > 0 || len(query.SoftAuthors) > 0 {
		authorState = ConformalAuthorSoft
	}

	primaryTitle := ""
	if len(query.Candidates) > 0 {
		primaryTitle = strings.TrimSpace(query.Candidates[0])
	}
	if primaryTitle == "" {
		primaryTitle = strings.TrimSpace(StripArchiveExt(query.Raw))
	}
	effSyls := PhoneticSyllableCount(primaryTitle)
	if effSyls == 0 {
		effSyls = m.matchedQKLen
	}
	lenBucket := ConformalLenShort
	if effSyls >= 5 {
		lenBucket = ConformalLenLong
	}

	recallBucket := ConformalRecallLexical
	if m.hit.RecallTier == RecallTierPhonetic || m.hit.RecallTier == RecallTierBiEncoder {
		recallBucket = ConformalRecallCrossLingual
	}
	return MondrianConformalBucket(authorState, lenBucket, recallBucket)
}

func applyMondrianConformalDecision(
	seriesName string,
	query ParsedQuery,
	best headBCandidateMetrics,
	metrics []headBCandidateMetrics,
	qualifiedHomonyms []headBCandidateMetrics,
	homonymTieBroken bool,
	topCands []SubjectCandidate,
	hasCleanExact bool,
	engine *MicroEngine,
) OfflineMatchOutcome {
	outcome := OfflineMatchOutcome{
		Decision:       MatchDecisionUnmatched,
		BestConfidence: best.finalConf,
		TopCandidates:  topCands,
	}
	if candidateHasHardVeto(best, hasCleanExact) {
		return outcome
	}

	qualifiedIDs := make(map[int64]bool, len(qualifiedHomonyms))
	for i := range qualifiedHomonyms {
		qualifiedIDs[qualifiedHomonyms[i].hit.Candidate.ID] = true
	}
	bestIsSoleQualified := len(qualifiedHomonyms) == 1 && qualifiedHomonyms[0].hit.Candidate.ID == best.hit.Candidate.ID
	bestWon2ATiebreak := homonymTieBroken && len(qualifiedHomonyms) >= 2 && qualifiedHomonyms[0].hit.Candidate.ID == best.hit.Candidate.ID
	bestIsCleanMainExact := best.isExact && best.edCompat >= 0

	p1 := best.finalConf
	p2 := 0.0
	for i := range metrics {
		cand := metrics[i]
		cid := cand.hit.Candidate.ID
		if cid == best.hit.Candidate.ID {
			continue
		}
		if candidateHasHardVeto(cand, hasCleanExact) {
			continue
		}
		if bestIsCleanMainExact && cand.edCompat < 0 {
			continue
		}
		if bestIsSoleQualified && !qualifiedIDs[cid] {
			continue
		}
		if bestWon2ATiebreak && (qualifiedIDs[cid] || !cand.isExact) {
			continue
		}
		if cand.finalConf > p2 {
			p2 = cand.finalConf
		}
	}

	bucket := computeConformalBucketForCandidate(query, best)
	confDec, _, used := engine.EvaluateMondrianConformal(bucket, p1, p2)
	if !used {
		if candidatePassesMatchThreshold(best, hasCleanExact, engine) {
			if biEncoderRequiresAmbiguousBrake(best) {
				outcome.Decision = MatchDecisionAmbiguous
				outcome.AmbiguousList = buildAmbiguousSummaries(qualifiedHomonyms, metrics, 3)
				return outcome
			}
			outcome.Decision = MatchDecisionMatched
			outcome.Metadata = ToScrapedMetadataWithQuery(seriesName, query, best.hit.Candidate)
		}
		return outcome
	}

	switch confDec {
	case MatchDecisionMatched:
		// Conformal quantiles may only tighten or corroborate decisions and must
		// never bypass candidatePassesMatchThreshold (< 0.72 anti-misbind floor)
		// or the Tier 2F authorless bi-encoder safety brake.
		if candidatePassesMatchThreshold(best, hasCleanExact, engine) {
			if biEncoderRequiresAmbiguousBrake(best) {
				outcome.Decision = MatchDecisionAmbiguous
				outcome.AmbiguousList = buildAmbiguousSummaries(qualifiedHomonyms, metrics, 3)
				return outcome
			}
			outcome.Decision = MatchDecisionMatched
			outcome.Metadata = ToScrapedMetadataWithQuery(seriesName, query, best.hit.Candidate)
		}
	case MatchDecisionAmbiguous:
		if best.finalConf >= 0.50 {
			outcome.Decision = MatchDecisionAmbiguous
			outcome.AmbiguousList = buildAmbiguousSummaries(qualifiedHomonyms, metrics, 3)
		}
	}
	return outcome
}
