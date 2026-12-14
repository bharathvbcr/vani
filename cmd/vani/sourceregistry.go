package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/bharathvbcr/Vani/internal/egress"
	"github.com/bharathvbcr/Vani/internal/pipeline"
	"github.com/bharathvbcr/Vani/internal/posting"
	"github.com/bharathvbcr/Vani/internal/sources"
	"github.com/bharathvbcr/Vani/internal/sources/adzuna"
	"github.com/bharathvbcr/Vani/internal/sources/amazon"
	"github.com/bharathvbcr/Vani/internal/sources/apple"
	"github.com/bharathvbcr/Vani/internal/sources/ashby"
	"github.com/bharathvbcr/Vani/internal/sources/atlassian"
	"github.com/bharathvbcr/Vani/internal/sources/avature"
	"github.com/bharathvbcr/Vani/internal/sources/bamboohr"
	"github.com/bharathvbcr/Vani/internal/sources/breezy"
	"github.com/bharathvbcr/Vani/internal/sources/deshaw"
	"github.com/bharathvbcr/Vani/internal/sources/dice"
	"github.com/bharathvbcr/Vani/internal/sources/eightfold"
	"github.com/bharathvbcr/Vani/internal/sources/feed"
	"github.com/bharathvbcr/Vani/internal/sources/gem"
	"github.com/bharathvbcr/Vani/internal/sources/google"
	"github.com/bharathvbcr/Vani/internal/sources/greenhouse"
	"github.com/bharathvbcr/Vani/internal/sources/hibob"
	"github.com/bharathvbcr/Vani/internal/sources/himalayas"
	"github.com/bharathvbcr/Vani/internal/sources/hirehive"
	"github.com/bharathvbcr/Vani/internal/sources/ibm"
	"github.com/bharathvbcr/Vani/internal/sources/icims"
	"github.com/bharathvbcr/Vani/internal/sources/jazzhr"
	"github.com/bharathvbcr/Vani/internal/sources/jibe"
	"github.com/bharathvbcr/Vani/internal/sources/jobvite"
	"github.com/bharathvbcr/Vani/internal/sources/lever"
	"github.com/bharathvbcr/Vani/internal/sources/manatal"
	"github.com/bharathvbcr/Vani/internal/sources/meta"
	"github.com/bharathvbcr/Vani/internal/sources/oraclehcm"
	"github.com/bharathvbcr/Vani/internal/sources/personio"
	"github.com/bharathvbcr/Vani/internal/sources/pinpoint"
	"github.com/bharathvbcr/Vani/internal/sources/recruitee"
	"github.com/bharathvbcr/Vani/internal/sources/remoteok"
	"github.com/bharathvbcr/Vani/internal/sources/rippling"
	"github.com/bharathvbcr/Vani/internal/sources/sitemap"
	"github.com/bharathvbcr/Vani/internal/sources/smartrecruiters"
	"github.com/bharathvbcr/Vani/internal/sources/srcutil"
	"github.com/bharathvbcr/Vani/internal/sources/successfactors"
	"github.com/bharathvbcr/Vani/internal/sources/talentbrew"
	"github.com/bharathvbcr/Vani/internal/sources/teamtailor"
	"github.com/bharathvbcr/Vani/internal/sources/tiktok"
	"github.com/bharathvbcr/Vani/internal/sources/workable"
	"github.com/bharathvbcr/Vani/internal/sources/workday"
	"github.com/bharathvbcr/Vani/internal/sources/ziprecruiter"
)

// SourceDeps holds the I/O dependencies needed by readBoards to assemble all
// ATS adapters without coupling readBoards to a concrete *egress.Client.
type SourceDeps struct {
	Doer        egress.Doer
	AppleDoer   egress.Doer
	PageFactory func(ctx context.Context) (sources.Source, func(), error)
}

type sourceBuildEnv struct {
	deps     SourceDeps
	w        *wired
	policy   pipeline.DropPolicy
	stored   func(sources.Board) []posting.Posting
	unusable func(posting.Key) bool
}

// sourceRegistration declaratively registers one ATS adapter in SourceRegistry.
type sourceRegistration struct {
	ATS    posting.ATS
	Simple func(d egress.Doer) sources.Source
	Build  func(env sourceBuildEnv) (sources.Source, error)
	Page   bool
}

// SourceRegistry is the single declarative catalog of every ATS adapter wired
// by Vani. Adding a new adapter requires one entry here.
var SourceRegistry = []sourceRegistration{
	{
		ATS:    posting.Greenhouse,
		Simple: greenhouse.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return env.w.greenhouseSource(env.deps.Doer)
		},
	},
	{ATS: posting.Lever, Simple: lever.New},
	{
		ATS:    posting.Ashby,
		Simple: ashby.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return env.w.ashbySourceWith(env.deps.Doer, env.policy, env.stored, env.unusable)
		},
	},
	{
		ATS:    posting.Workday,
		Simple: workday.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return workday.NewWith(env.deps.Doer, workday.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDropsFor(env.policy, pipeline.ListedLocationCaps{MayHaveExtraLocations: true, MayBeRemote: true}),
				Report: func(b sources.Board, st workday.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, workdayFetch(st))
				},
			})
		},
	},
	{ATS: posting.Amazon, Simple: amazon.New},
	{ATS: posting.Google, Simple: google.New},
	{
		ATS:    posting.Apple,
		Simple: apple.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			ad := env.deps.AppleDoer
			if ad == nil {
				ad = env.deps.Doer
			}
			return apple.NewWith(ad, apple.Options{
				Stored:   env.stored,
				Unusable: env.unusable,
				Report: func(b sources.Board, st apple.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, appleFetch(st))
				},
			}), nil
		},
	},
	{
		ATS:    posting.Eightfold,
		Simple: eightfold.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return eightfold.NewWith(env.deps.Doer, eightfold.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st eightfold.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, eightfoldFetch(st))
				},
			}), nil
		},
	},
	{ATS: posting.Jibe, Simple: jibe.New},
	{ATS: posting.Gem, Simple: gem.New},
	{
		ATS:    posting.SmartRecruiters,
		Simple: smartrecruiters.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return smartrecruiters.NewWith(env.deps.Doer, smartrecruiters.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st smartrecruiters.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, smartRecruitersFetch(st))
				},
			})
		},
	},
	{
		ATS:    posting.IBM,
		Simple: ibm.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return ibm.NewWith(env.deps.Doer, ibm.Options{
				Report: func(b sources.Board, st ibm.Stats) { env.w.noteBoardFetch(b, ibmFetch(st)) },
			}), nil
		},
	},
	{
		ATS:    posting.Avature,
		Simple: avature.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return avature.NewWith(env.deps.Doer, avature.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st avature.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, avatureFetch(st))
				},
			}), nil
		},
	},
	{ATS: posting.DEShaw, Simple: deshaw.New},
	{ATS: posting.Atlassian, Simple: atlassian.New},
	{
		ATS:    posting.Meta,
		Simple: meta.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return meta.NewWith(env.deps.Doer, meta.Options{
				Stored:   env.stored,
				Unusable: env.unusable,
				Report: func(b sources.Board, st meta.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, metaFetch(st))
				},
			})
		},
	},
	{
		ATS:    posting.Jobvite,
		Simple: jobvite.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return jobvite.NewWith(env.deps.Doer, jobvite.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st jobvite.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, jobviteFetch(st))
				},
			})
		},
	},
	{
		ATS:    posting.OracleHCM,
		Simple: oraclehcm.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return oraclehcm.NewWith(env.deps.Doer, oraclehcm.Options{
				Stored:   env.stored,
				Unusable: env.unusable,
				Report: func(b sources.Board, st oraclehcm.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, oracleFetch(st))
				},
			})
		},
	},
	{
		ATS:    posting.Rippling,
		Simple: rippling.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return rippling.NewWith(env.deps.Doer, rippling.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st rippling.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, ripplingFetch(st))
				},
			})
		},
	},
	{
		ATS:    posting.Workable,
		Simple: workable.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return workable.NewWith(env.deps.Doer, workable.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDropsFor(env.policy, pipeline.ListedLocationCaps{MayHaveExtraLocations: true, MayBeRemote: true}),
				Report: func(b sources.Board, st workable.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, workableFetch(st))
				},
			})
		},
	},
	{ATS: posting.Recruitee, Simple: recruitee.New},
	{ATS: posting.Pinpoint, Simple: pinpoint.New},
	{
		ATS:    posting.BambooHR,
		Simple: bamboohr.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return bamboohr.NewWith(env.deps.Doer, bamboohr.Options{
				Stored:                env.stored,
				Unusable:              env.unusable,
				DropListedRemoteKnown: env.w.listedDropsBambooHR(env.policy),
				Report: func(b sources.Board, st srcutil.DetailStats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, detailFetch(st))
				},
			}), nil
		},
	},
	{ATS: posting.Personio, Simple: personio.New},
	{ATS: posting.Breezy, Simple: breezy.New},
	{ATS: posting.Teamtailor, Simple: teamtailor.New},
	{ATS: posting.HireHive, Simple: hirehive.New},
	{ATS: posting.HiBob, Simple: hibob.New},
	{ATS: posting.Manatal, Simple: manatal.New},
	{
		// Classic iCIMS sitemaps name job pages only: bounded as TalentBrew
		// and Jobvite are, at icims.MaxDetails pages a board a run.
		ATS:    posting.ICIMS,
		Simple: icims.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return icims.NewWith(env.deps.Doer, icims.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st icims.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, icimsFetch(st))
				},
			})
		},
	},
	{
		// JazzHR /apply lists titles and links without descriptions: bounded
		// at jazzhr.MaxDetails detail pages a board a run.
		ATS:    posting.JazzHR,
		Simple: jazzhr.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return jazzhr.NewWith(env.deps.Doer, jazzhr.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st jazzhr.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, jazzhrFetch(st))
				},
			})
		},
	},
	{ATS: posting.TikTok, Simple: tiktok.New},
	{
		ATS:    posting.TalentBrew,
		Simple: talentbrew.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return talentbrew.NewWith(env.deps.Doer, talentbrew.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDropsFor(env.policy, pipeline.ListedLocationCaps{MissingCountry: true, MayHaveExtraLocations: true, MayBeRemote: true}),
				Report: func(b sources.Board, st talentbrew.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, talentBrewFetch(st))
				},
			})
		},
	},
	{
		ATS:    posting.SuccessFactors,
		Simple: successfactors.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return successfactors.NewWith(env.deps.Doer, successfactors.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st successfactors.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, detailFetch(st))
				},
			})
		},
	},
	{
		ATS:    posting.Sitemap,
		Simple: sitemap.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return sitemap.NewWith(env.deps.Doer, sitemap.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st sitemap.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					env.w.noteBoardFetch(b, detailFetch(st))
				},
			})
		},
	},
	{
		ATS:    posting.Himalayas,
		Simple: himalayas.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			// An optional Bearer API key (environment, else the login
			// Keychain); the report carries a tolerated shortfall to
			// reconcileBoard (ReconcileShort).
			return himalayas.NewWith(env.deps.Doer, himalayas.Options{
				Credentials: env.w.himalayasCredentials,
				Report:      func(b sources.Board, st himalayas.Stats) { env.w.noteBoardFetch(b, himalayasFetch(st)) },
			}), nil
		},
	},
	{
		ATS:    posting.RemoteOK,
		Simple: remoteok.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return remoteok.NewWith(env.deps.Doer, remoteok.Options{
				Report: func(b sources.Board, st remoteok.Stats) { env.w.noteBoardFetch(b, remoteOKFetch(st)) },
			})
		},
	},
	{
		ATS:    posting.ZipRecruiter,
		Simple: ziprecruiter.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return ziprecruiter.NewWith(env.deps.Doer, ziprecruiter.Options{
				Report: func(b sources.Board, st ziprecruiter.Stats) { env.w.noteBoardFetch(b, zipRecruiterFetch(st)) },
			})
		},
	},
	{
		ATS:    posting.Adzuna,
		Simple: adzuna.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return adzuna.NewWith(env.deps.Doer, adzuna.Options{
				Credentials: env.w.adzunaCredentials,
				Stored:      env.stored,
				Report:      func(b sources.Board, st adzuna.Stats) { env.w.noteBoardFetch(b, adzunaFetch(st)) },
			})
		},
	},
	{
		ATS:    posting.Dice,
		Simple: dice.New,
		Build: func(env sourceBuildEnv) (sources.Source, error) {
			return dice.NewWith(env.deps.Doer, dice.Options{
				Stored:     env.stored,
				Unusable:   env.unusable,
				DropListed: env.w.listedDrops(env.policy),
				Report: func(b sources.Board, st dice.Stats) {
					env.w.warnf("board %s/%s: details %+v", b.ATS, b.Token, st)
					if line := diceShortLine(b, st); line != "" {
						env.w.warnf("%s", line)
					}
					env.w.noteBoardFetch(b, diceFetch(st))
				},
			})
		},
	},
	{ATS: posting.Feed, Simple: feed.New},
	{ATS: posting.Page, Page: true},
}

// apiSources returns a map of all non-page adapters built with default options.
func apiSources(d egress.Doer) map[posting.ATS]sources.Source {
	out := make(map[posting.ATS]sources.Source, len(SourceRegistry))
	for _, reg := range SourceRegistry {
		if reg.Page || reg.Simple == nil {
			continue
		}
		out[reg.ATS] = reg.Simple(d)
	}
	return out
}

// assembleSources builds every registered adapter for a run using deps.
// If any careers-page board is configured, PageFactory is called; a page
// startup error is returned via pageErr so API boards still run.
func assembleSources(ctx context.Context, w *wired, deps SourceDeps, policy pipeline.DropPolicy,
	stored func(sources.Board) []posting.Posting, unusable func(posting.Key) bool) (srcs map[posting.ATS]sources.Source, stop func(), pageErr error, err error) {
	env := sourceBuildEnv{deps: deps, w: w, policy: policy, stored: stored, unusable: unusable}
	srcs = make(map[posting.ATS]sources.Source, len(SourceRegistry))
	stop = func() {}
	for _, reg := range SourceRegistry {
		if reg.Page {
			if !w.hasPageBoard() {
				continue
			}
			if deps.PageFactory == nil {
				pageErr = errors.New("careers-page source not configured")
				w.warnf("careers-page boards disabled: %v", pageErr)
				continue
			}
			src, pageStop, perr := deps.PageFactory(ctx)
			if perr != nil {
				w.warnf("careers-page boards disabled: %v", perr)
				pageErr = perr
				continue
			}
			if pageStop != nil {
				stop = pageStop
			}
			srcs[reg.ATS] = src
			continue
		}
		var src sources.Source
		if reg.Build != nil {
			src, err = reg.Build(env)
			if err != nil {
				stop()
				return nil, nil, nil, fmt.Errorf("source %s: %w", reg.ATS, err)
			}
		} else if reg.Simple != nil {
			src = reg.Simple(deps.Doer)
		}
		if src != nil {
			srcs[reg.ATS] = src
		}
	}
	return srcs, stop, pageErr, nil
}

type noopDoer struct{}

func (noopDoer) Do(context.Context, *http.Request) (*http.Response, error) {
	return nil, errors.New("noop doer")
}

var (
	capsOnce  sync.Once
	capsCache map[posting.ATS]sources.BoardCapabilities
)

// sourceCapabilities returns the BoardCapabilities declared by the registered
// adapter for ats (via sources.CapabilityProvider).
func sourceCapabilities(ats posting.ATS) sources.BoardCapabilities {
	capsOnce.Do(func() {
		capsCache = make(map[posting.ATS]sources.BoardCapabilities, len(SourceRegistry))
		for _, reg := range SourceRegistry {
			if reg.Simple == nil {
				continue
			}
			capsCache[reg.ATS] = sources.CapabilitiesOf(reg.Simple(noopDoer{}))
		}
	})
	return capsCache[ats]
}
