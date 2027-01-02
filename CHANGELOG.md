# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
Release Please generates new entries from conventional squash commits on
`main`; richer or multi-entry notes can be added through commit overrides or by
editing the release PR.

## [0.353.0](https://github.com/avivsinai/agent-message-queue/compare/v0.352.0...v0.353.0) (2027-01-02)


### Bug Fixes

* **board:** show a Claude report that has no limit numbers ([#3418](https://github.com/avivsinai/agent-message-queue/issues/3418)) ([210b8ea](https://github.com/avivsinai/agent-message-queue/commit/210b8ea4f4e4f297b28c7401d03dd4d6925acee9))
* **board:** show answered question details ([#3416](https://github.com/avivsinai/agent-message-queue/issues/3416)) ([26ce2e9](https://github.com/avivsinai/agent-message-queue/commit/26ce2e9be7e4f90cc1fde3cd08886b3f10e63bd1))

## [0.352.0](https://github.com/avivsinai/agent-message-queue/compare/v0.351.0...v0.352.0) (2027-01-02)


### Features

* **owner:** add durable follow records ([#3408](https://github.com/avivsinai/agent-message-queue/issues/3408)) ([99c353e](https://github.com/avivsinai/agent-message-queue/commit/99c353ed965b1cf80562b0674bf56383c6fc6b5d))
* **wake:** record Codex prompt submits ([#3413](https://github.com/avivsinai/agent-message-queue/issues/3413)) ([184428c](https://github.com/avivsinai/agent-message-queue/commit/184428c6297282d1628af72597b7f51c623b94cc))

## [0.351.0](https://github.com/avivsinai/agent-message-queue/compare/v0.350.1...v0.351.0) (2027-01-02)


### Features

* **board:** cover approved team resume with launch trust ([#3406](https://github.com/avivsinai/agent-message-queue/issues/3406)) ([625e3e0](https://github.com/avivsinai/agent-message-queue/commit/625e3e0a1c8f216a72b4f18bf4dda31bfe58268e))
* **board:** name each work card's next step ([#3409](https://github.com/avivsinai/agent-message-queue/issues/3409)) ([4d0c33e](https://github.com/avivsinai/agent-message-queue/commit/4d0c33e82e6ea2308940b9068a0b1b0e5b2b0cc4))


### Bug Fixes

* **board:** correct missing usage guidance ([#3410](https://github.com/avivsinai/agent-message-queue/issues/3410)) ([6044298](https://github.com/avivsinai/agent-message-queue/commit/604429814e178e91a87b893244aa299e8105d066))

## [0.350.1](https://github.com/avivsinai/agent-message-queue/compare/v0.350.0...v0.350.1) (2027-01-02)


### Bug Fixes

* **board:** send one notice for each empty ready queue ([#3405](https://github.com/avivsinai/agent-message-queue/issues/3405)) ([dfe8047](https://github.com/avivsinai/agent-message-queue/commit/dfe8047fe100f12f9060e34edaeeb95f5c32ec97))
* **board:** show the launch default when registering a team repository ([#3399](https://github.com/avivsinai/agent-message-queue/issues/3399)) ([daf71f4](https://github.com/avivsinai/agent-message-queue/commit/daf71f4e42b636d73639412900b868ad7968cc0d))
* **board:** show when a Grok seat waits on a prompt ([#3400](https://github.com/avivsinai/agent-message-queue/issues/3400)) ([2248180](https://github.com/avivsinai/agent-message-queue/commit/2248180ad0c6f7eca1617637a4efd5c24011aec5))
* **wake:** give precise remedies in the dialog hook notice ([#3398](https://github.com/avivsinai/agent-message-queue/issues/3398)) ([43746b7](https://github.com/avivsinai/agent-message-queue/commit/43746b7a79c30d3598d88e01c640a6f869ef13d5))
* **wake:** hold a likely draft for at least five minutes ([#3343](https://github.com/avivsinai/agent-message-queue/issues/3343)) ([c388bf4](https://github.com/avivsinai/agent-message-queue/commit/c388bf4d9198bd3ca0b1c71c8c89d22dcc0f8ff1))


### Performance Improvements

* **release:** parallelize macOS release notarization ([#3356](https://github.com/avivsinai/agent-message-queue/issues/3356)) ([2ef68ee](https://github.com/avivsinai/agent-message-queue/commit/2ef68ee205a9689cc5a2807bbb432147aab3f137))

## [0.350.0](https://github.com/avivsinai/agent-message-queue/compare/v0.349.0...v0.350.0) (2027-01-02)


### Features

* **board:** do not count brief-change review rounds against the coder ([#3389](https://github.com/avivsinai/agent-message-queue/issues/3389)) ([086c059](https://github.com/avivsinai/agent-message-queue/commit/086c05900c8d06e18c26ccda23ebb5f6a7c4ceb4))
* **wake:** report missing dialog hooks at setup and launch ([#3386](https://github.com/avivsinai/agent-message-queue/issues/3386)) ([a5d8f38](https://github.com/avivsinai/agent-message-queue/commit/a5d8f38fa84b61b7ec5ad7c25d01cbe73ee22024))

## [0.349.0](https://github.com/avivsinai/agent-message-queue/compare/v0.348.0...v0.349.0) (2027-01-02)


### Features

* **board:** open popup board without token arguments ([#3391](https://github.com/avivsinai/agent-message-queue/issues/3391)) ([f1c95c2](https://github.com/avivsinai/agent-message-queue/commit/f1c95c2adcf0335c176c35d7ad40c61ae38477bc))
* **board:** open the board on coordinator start, with a desktop gate ([#3392](https://github.com/avivsinai/agent-message-queue/issues/3392)) ([ec3adfc](https://github.com/avivsinai/agent-message-queue/commit/ec3adfc0214e244e9149fe5c94bc3369078eb6fe))

## [0.348.0](https://github.com/avivsinai/agent-message-queue/compare/v0.347.0...v0.348.0) (2027-01-01)


### Features

* **board:** add six-stage retro delivery flow ([#3369](https://github.com/avivsinai/agent-message-queue/issues/3369)) ([66f691c](https://github.com/avivsinai/agent-message-queue/commit/66f691c5a2e8f076aec2927e55ae20a385284c7d))


### Performance Improvements

* **ci:** fast-path documentation-only PRs ([#3381](https://github.com/avivsinai/agent-message-queue/issues/3381)) ([06dc7e5](https://github.com/avivsinai/agent-message-queue/commit/06dc7e5ab3ecce55f3dcc0cb9dc1384421514858))
* **release:** drop redundant release-tag test runs ([#3382](https://github.com/avivsinai/agent-message-queue/issues/3382)) ([ce4f709](https://github.com/avivsinai/agent-message-queue/commit/ce4f7096ad52330066274db66c0d19cb6b8b8965))

## [0.347.0](https://github.com/avivsinai/agent-message-queue/compare/v0.346.0...v0.347.0) (2027-01-01)


### Features

* **dispatch:** follow plans with serialized login claims ([#3371](https://github.com/avivsinai/agent-message-queue/issues/3371)) ([74a6336](https://github.com/avivsinai/agent-message-queue/commit/74a63369b2b35498c11f7bc6c033bbe56733854e))
* **door:** add one-step init, doctor, setup commands and amq-door skill ([#3373](https://github.com/avivsinai/agent-message-queue/issues/3373)) ([fcc9f66](https://github.com/avivsinai/agent-message-queue/commit/fcc9f666fb4656866012639260faf3c0ca742e36))


### Bug Fixes

* **board:** clean folder paths and child errors in terminal text ([#3366](https://github.com/avivsinai/agent-message-queue/issues/3366)) ([a601a08](https://github.com/avivsinai/agent-message-queue/commit/a601a08673c4bdd64fe32a1c16d27f33c718aef5))
* **board:** clean the remaining names in terminal text ([#3364](https://github.com/avivsinai/agent-message-queue/issues/3364)) ([bce028b](https://github.com/avivsinai/agent-message-queue/commit/bce028b52b3d033c2b4c7edf52d710e0c4be1094))
* **board:** keep requests available during doctor timeout ([#3375](https://github.com/avivsinai/agent-message-queue/issues/3375)) ([a9a0bcc](https://github.com/avivsinai/agent-message-queue/commit/a9a0bcc6a0267bd14d1f17f5d1c3d88e8f0d3137))
* **board:** keep Teams controls clear and focused ([#3376](https://github.com/avivsinai/agent-message-queue/issues/3376)) ([ef12db9](https://github.com/avivsinai/agent-message-queue/commit/ef12db925db02e4c90cc1de992f8486ede8c0091))
* **cli:** discover nested commands from registry ([#3370](https://github.com/avivsinai/agent-message-queue/issues/3370)) ([0e4e1f9](https://github.com/avivsinai/agent-message-queue/commit/0e4e1f9d5e52b5c3e081eb0edd5870782dcaf6d3))
* **close:** stop Claude seats without dialog hooks ([#3362](https://github.com/avivsinai/agent-message-queue/issues/3362)) ([ce2b7f5](https://github.com/avivsinai/agent-message-queue/commit/ce2b7f5d637a2f627fcab16acae04033a4387aa7))
* **thread:** handle mail moved to cur during collect ([#3365](https://github.com/avivsinai/agent-message-queue/issues/3365)) ([70ccdd6](https://github.com/avivsinai/agent-message-queue/commit/70ccdd6210b4855b67e3ffb47d439b91ada7e171))


### Performance Improvements

* **thread:** find previous reviews by identity ([#3368](https://github.com/avivsinai/agent-message-queue/issues/3368)) ([6408c7c](https://github.com/avivsinai/agent-message-queue/commit/6408c7cddb8359c77c8fc4416ce75a5183f04038))

## [0.346.0](https://github.com/avivsinai/agent-message-queue/compare/v0.345.0...v0.346.0) (2027-01-01)


### Features

* **board:** one Chart and List switch on the Teams page ([#3345](https://github.com/avivsinai/agent-message-queue/issues/3345)) ([63564d4](https://github.com/avivsinai/agent-message-queue/commit/63564d45dcd4376ed99c1b6c1f5d8d5c7fe13c2c))
* **coop:** record a declared role with amq coop exec --role ([#3332](https://github.com/avivsinai/agent-message-queue/issues/3332)) ([5046ea7](https://github.com/avivsinai/agent-message-queue/commit/5046ea765fcbb0884f69a188994a13ba37545dcd))
* **dispatch:** admit work during review and parked waits ([#3339](https://github.com/avivsinai/agent-message-queue/issues/3339)) ([578caa6](https://github.com/avivsinai/agent-message-queue/commit/578caa68f16dd36f45964b00a500950a2919c48c))
* **launch:** stop verified idle Codex seats on team close ([#3348](https://github.com/avivsinai/agent-message-queue/issues/3348)) ([3e6ca89](https://github.com/avivsinai/agent-message-queue/commit/3e6ca896374977a0e7c2bb2558592f9c1e351be5)), closes [#3200](https://github.com/avivsinai/agent-message-queue/issues/3200)


### Bug Fixes

* **acp:** handle detached observer after turn completion in mirror test ([#3359](https://github.com/avivsinai/agent-message-queue/issues/3359)) ([71a9fca](https://github.com/avivsinai/agent-message-queue/commit/71a9fcad1eed8cacf984e07df5eaaf90035e4666))
* **board:** clean home and participant names in terminal text ([#3354](https://github.com/avivsinai/agent-message-queue/issues/3354)) ([f4e7098](https://github.com/avivsinai/agent-message-queue/commit/f4e70982f8b70592f608b6b92c394fe52ddca0ce))
* **board:** complete a team request only after its seats start ([#3330](https://github.com/avivsinai/agent-message-queue/issues/3330)) ([6e63156](https://github.com/avivsinai/agent-message-queue/commit/6e6315604b1ccd2d256425c2fe8bd33aaf58673b))
* **board:** explain inactive collection ([#3317](https://github.com/avivsinai/agent-message-queue/issues/3317)) ([682d280](https://github.com/avivsinai/agent-message-queue/commit/682d28067ec36d4e11f206053d485b81c783d6b0))
* **board:** fold old Teams seats and clarify work ownership ([#3350](https://github.com/avivsinai/agent-message-queue/issues/3350)) ([e372028](https://github.com/avivsinai/agent-message-queue/commit/e372028b908e343a6c16ec0b30c74a174d6d90bd))
* **board:** replace command copy buttons with plain guidance ([#3318](https://github.com/avivsinai/agent-message-queue/issues/3318)) ([14eb77a](https://github.com/avivsinai/agent-message-queue/commit/14eb77a06efc8d186ad476d1093824bedb995ca2))
* **board:** restore delivered planner history ([#3347](https://github.com/avivsinai/agent-message-queue/issues/3347)) ([d1ad324](https://github.com/avivsinai/agent-message-queue/commit/d1ad324f97ffd51c6b6c2bb2c5ce91f2e64c38ba))
* **plan:** disclose starting time estimates ([#3360](https://github.com/avivsinai/agent-message-queue/issues/3360)) ([0a52ce2](https://github.com/avivsinai/agent-message-queue/commit/0a52ce2f6822441ed85de65a6d37e034e2ffae68))
* **remote:** preserve events schema and lock manifest on link add ([#3352](https://github.com/avivsinai/agent-message-queue/issues/3352)) ([1133913](https://github.com/avivsinai/agent-message-queue/commit/11339134aee11d3edb10e0c5a5fc34e4c828c551))
* **team:** tell the requester when a Claude seat waits at folder trust ([#3331](https://github.com/avivsinai/agent-message-queue/issues/3331)) ([003432e](https://github.com/avivsinai/agent-message-queue/commit/003432ed06f75ab32f251f6da5012fdb775c4002))


### Performance Improvements

* **ci:** reserve macOS for pull requests and release commits ([#3353](https://github.com/avivsinai/agent-message-queue/issues/3353)) ([33c5fad](https://github.com/avivsinai/agent-message-queue/commit/33c5fad2e2f82bac759ece9280429d4c079961ee))
* **thread:** check timed requests for replies in one pass ([#3361](https://github.com/avivsinai/agent-message-queue/issues/3361)) ([9c69237](https://github.com/avivsinai/agent-message-queue/commit/9c6923753b5d986625e5f4b18ee999650da6a5bb))

## [0.345.0](https://github.com/avivsinai/agent-message-queue/compare/v0.344.0...v0.345.0) (2027-01-01)


### Features

* **board:** show stored flow plan on the Work page ([#3326](https://github.com/avivsinai/agent-message-queue/issues/3326)) ([ce06a0d](https://github.com/avivsinai/agent-message-queue/commit/ce06a0d273668de2b6a045fc8c5bfc41b2f4d194))
* **dispatch:** flag due releases, stalled work and old ready tasks ([#3337](https://github.com/avivsinai/agent-message-queue/issues/3337)) ([7b8de6a](https://github.com/avivsinai/agent-message-queue/commit/7b8de6ac1058284c295fcf6a5822dcaf03291ba8))
* **door:** add amq-door status health and TLS security check ([#3338](https://github.com/avivsinai/agent-message-queue/issues/3338)) ([06967cd](https://github.com/avivsinai/agent-message-queue/commit/06967cdc6d684607358f0a650c04c9515c691c17)), closes [#3176](https://github.com/avivsinai/agent-message-queue/issues/3176)
* **link:** add amq-link status health and TLS security check ([#3328](https://github.com/avivsinai/agent-message-queue/issues/3328)) ([73e5333](https://github.com/avivsinai/agent-message-queue/commit/73e533319bd39db30bd43efd37733159c7af69be)), closes [#3176](https://github.com/avivsinai/agent-message-queue/issues/3176)


### Bug Fixes

* **board:** collect updates while serving ([#3316](https://github.com/avivsinai/agent-message-queue/issues/3316)) ([c5954ed](https://github.com/avivsinai/agent-message-queue/commit/c5954ed9e719987956f85d44abd585a8f1fe57b9))
* **board:** show one "AMQ Board" title and keep the project in the tab ([#3324](https://github.com/avivsinai/agent-message-queue/issues/3324)) ([b98bc04](https://github.com/avivsinai/agent-message-queue/commit/b98bc048395e192d06bc183fdbe09b1846e0caa6))
* **launch:** keep the main layout followers in one row ([#3325](https://github.com/avivsinai/agent-message-queue/issues/3325)) ([10d9511](https://github.com/avivsinai/agent-message-queue/commit/10d95113ab5ed469f090d3c4a55855391cdb9924))
* **usage:** recover late Claude quota readings on the next injection ([#3342](https://github.com/avivsinai/agent-message-queue/issues/3342)) ([a8d5680](https://github.com/avivsinai/agent-message-queue/commit/a8d5680f5af4d0f3ce1d30b65f4e089124a57545))

## [0.344.0](https://github.com/avivsinai/agent-message-queue/compare/v0.343.0...v0.344.0) (2027-01-01)


### Features

* **route:** add dispatch.plan config and flow planner docs ([#3327](https://github.com/avivsinai/agent-message-queue/issues/3327)) ([e6b5f0f](https://github.com/avivsinai/agent-message-queue/commit/e6b5f0f2e1610e7ab42b02d33b5b38821b9d7494))


### Bug Fixes

* **board:** keep owner-assigned work out of agent build plans ([#3329](https://github.com/avivsinai/agent-message-queue/issues/3329)) ([dac4791](https://github.com/avivsinai/agent-message-queue/commit/dac47918a0525dd3efed12a14cbc573c46747e84))
* **dispatch:** reject plans that do not match their snapshot ([#3333](https://github.com/avivsinai/agent-message-queue/issues/3333)) ([409a2fa](https://github.com/avivsinai/agent-message-queue/commit/409a2fac41b6f470054716fa23270437194e6d49))
* **pi:** release prompt state when a chat closes ([#3334](https://github.com/avivsinai/agent-message-queue/issues/3334)) ([3814011](https://github.com/avivsinai/agent-message-queue/commit/3814011048cc4b52a382deb8c7d575bdb927e037))
* **usage:** keep Claude quota windows tied to their own sessions ([#3335](https://github.com/avivsinai/agent-message-queue/issues/3335)) ([6acbc7d](https://github.com/avivsinai/agent-message-queue/commit/6acbc7d67eb18b50d3a8bcbc54e087b08af918e6))

## [0.343.0](https://github.com/avivsinai/agent-message-queue/compare/v0.342.3...v0.343.0) (2027-01-01)


### Features

* **lead:** require task tags and verifiable coder briefs ([#3319](https://github.com/avivsinai/agent-message-queue/issues/3319)) ([772fa4a](https://github.com/avivsinai/agent-message-queue/commit/772fa4a4a1b71ec0c16368510b4b31118ad8efcc))


### Bug Fixes

* **board:** wait for an active collector ([#3315](https://github.com/avivsinai/agent-message-queue/issues/3315)) ([0dd61c1](https://github.com/avivsinai/agent-message-queue/commit/0dd61c13a23ba6f621182a7ea603015248157d8d))
* **launch:** let a coordinator close and resume its own teams from the hub ([#3314](https://github.com/avivsinai/agent-message-queue/issues/3314)) ([e6c2e77](https://github.com/avivsinai/agent-message-queue/commit/e6c2e77ffd7416e44516fa01c7351c200a16db3b))
* **team:** require owner seat choices for coordinator requests ([#3313](https://github.com/avivsinai/agent-message-queue/issues/3313)) ([cb064ae](https://github.com/avivsinai/agent-message-queue/commit/cb064aebd53e9b118c3b6d04e1797262169e24bf))

## [0.342.3](https://github.com/avivsinai/agent-message-queue/compare/v0.342.2...v0.342.3) (2027-01-01)


### Bug Fixes

* **coop:** name Codex trust startup holds ([#3310](https://github.com/avivsinai/agent-message-queue/issues/3310)) ([c6414ac](https://github.com/avivsinai/agent-message-queue/commit/c6414acbdf2c73001cea46e16a1e55b16be6ee7c))

## [0.342.2](https://github.com/avivsinai/agent-message-queue/compare/v0.342.1...v0.342.2) (2027-01-01)


### Bug Fixes

* **board:** keep known model ratios with unattributed tasks ([#3308](https://github.com/avivsinai/agent-message-queue/issues/3308)) ([53f50bd](https://github.com/avivsinai/agent-message-queue/commit/53f50bd8a0579a5dacb9b58128c6730d8c016e36))
* **board:** load the Inbox after a finished team request ([#3307](https://github.com/avivsinai/agent-message-queue/issues/3307)) ([194b5bf](https://github.com/avivsinai/agent-message-queue/commit/194b5bf7ebeadfbd7f238f0476d18b7866b0f031))
* **coop:** hold the Claude doorbell only while folder trust is pending ([#3309](https://github.com/avivsinai/agent-message-queue/issues/3309)) ([a312962](https://github.com/avivsinai/agent-message-queue/commit/a312962bc15e7d10eff818c5acf99327bf28b1c1))

## [0.342.1](https://github.com/avivsinai/agent-message-queue/compare/v0.342.0...v0.342.1) (2027-01-01)


### Dependencies

* bump github.com/creack/pty in / ([#3301](https://github.com/avivsinai/agent-message-queue/issues/3301)) ([19f5ae6](https://github.com/avivsinai/agent-message-queue/commit/19f5ae6f73c6369fbd505f4310d013cec5346a95))

## [0.342.0](https://github.com/avivsinai/agent-message-queue/compare/v0.341.0...v0.342.0) (2026-12-31)


### Features

* **dispatch:** route assignments to paired hosts ([#3299](https://github.com/avivsinai/agent-message-queue/issues/3299)) ([965f0e1](https://github.com/avivsinai/agent-message-queue/commit/965f0e19cf5b5ab2342c1216f2becbfe28f8ad65))

## [0.341.0](https://github.com/avivsinai/agent-message-queue/compare/v0.340.0...v0.341.0) (2026-12-31)


### Features

* **board:** dismiss messages on the Inbox page and bring them back ([#3295](https://github.com/avivsinai/agent-message-queue/issues/3295)) ([b5445da](https://github.com/avivsinai/agent-message-queue/commit/b5445dab8514bdfae81a2a7e5684fc4d2f72cb89))
* **launch:** close idle Claude seats through terminal exit ([#3292](https://github.com/avivsinai/agent-message-queue/issues/3292)) ([5664db7](https://github.com/avivsinai/agent-message-queue/commit/5664db7eda13ccf41cafe1ead3da2162166a999f))

## [0.340.0](https://github.com/avivsinai/agent-message-queue/compare/v0.339.0...v0.340.0) (2026-12-31)


### Features

* **bridge:** arm sender reminders for remote requests ([#3291](https://github.com/avivsinai/agent-message-queue/issues/3291)) ([8312ed1](https://github.com/avivsinai/agent-message-queue/commit/8312ed16ccc1e0dedea7a443d76acd94a4507bf0))
* **dispatch:** learn durations from finished work ([#3293](https://github.com/avivsinai/agent-message-queue/issues/3293)) ([b068ba9](https://github.com/avivsinai/agent-message-queue/commit/b068ba9557d661bf046d7b02f95a71f7b50edfef))
* **usage:** read Claude quota events from headless streams ([#3288](https://github.com/avivsinai/agent-message-queue/issues/3288)) ([129a044](https://github.com/avivsinai/agent-message-queue/commit/129a04447e8676e7cce030db5b119128bf6f2ad7))

## [0.339.0](https://github.com/avivsinai/agent-message-queue/compare/v0.338.0...v0.339.0) (2026-12-31)


### Features

* **board:** follow own issues and PRs in outside public repositories ([#3285](https://github.com/avivsinai/agent-message-queue/issues/3285)) ([5e6bed6](https://github.com/avivsinai/agent-message-queue/commit/5e6bed6fd11943b8a9098287dd472b7303aee9bf))
* **board:** open the Inbox with one fact, four tabs and no letter keys ([#3290](https://github.com/avivsinai/agent-message-queue/issues/3290)) ([017ba4a](https://github.com/avivsinai/agent-message-queue/commit/017ba4a12e0dabaf795a7853072809fceb8eb4f8))
* **dispatch:** collect and show who should do what next ([#3252](https://github.com/avivsinai/agent-message-queue/issues/3252)) ([b876a8b](https://github.com/avivsinai/agent-message-queue/commit/b876a8bf9567821e9198d92f90cc936531959fbf))
* **plugins:** bundle AMQ skills under plugins/amq-cli for directory submission ([#3289](https://github.com/avivsinai/agent-message-queue/issues/3289)) ([def5310](https://github.com/avivsinai/agent-message-queue/commit/def5310cd02a89b3b7f96088831b32db8228d0ce))


### Bug Fixes

* **board:** drop a prompt's floor notice from the Inbox once the prompt is over ([#3287](https://github.com/avivsinai/agent-message-queue/issues/3287)) ([2376dd2](https://github.com/avivsinai/agent-message-queue/commit/2376dd2adc2d3d4f5fa8562f3c82d5c3e4d93d80))

## [0.338.0](https://github.com/avivsinai/agent-message-queue/compare/v0.337.0...v0.338.0) (2026-12-31)


### Features

* **session:** bring an archived session back with one command ([#3282](https://github.com/avivsinai/agent-message-queue/issues/3282)) ([4be4bef](https://github.com/avivsinai/agent-message-queue/commit/4be4befa3a2de9549dfa21c58a6dcc76132c5896))
* **setup:** give a new coordinator its rules at start and resume ([#3283](https://github.com/avivsinai/agent-message-queue/issues/3283)) ([e0065d4](https://github.com/avivsinai/agent-message-queue/commit/e0065d465929959231543d35dd538ea8eec5180c))
* **setup:** make the board of a new coordinator hub so it can request its first team ([#3280](https://github.com/avivsinai/agent-message-queue/issues/3280)) ([8c504f8](https://github.com/avivsinai/agent-message-queue/commit/8c504f8a4b5e0ff6c6e9714ee3a23f3bc2114271))


### Bug Fixes

* **board:** refresh stale cost and model views ([#3277](https://github.com/avivsinai/agent-message-queue/issues/3277)) ([0dc1d99](https://github.com/avivsinai/agent-message-queue/commit/0dc1d993d2b8b399aeda992a92d328d7ecf04041))
* **wake:** stop reporting Codex requests that Codex reviews itself ([#3272](https://github.com/avivsinai/agent-message-queue/issues/3272)) ([5894faa](https://github.com/avivsinai/agent-message-queue/commit/5894faaa19c4e68b6f0095a6098a6daea756905e))
* **wake:** tell external participants how a Claude Code chat gets woken ([#3278](https://github.com/avivsinai/agent-message-queue/issues/3278)) ([0a8d235](https://github.com/avivsinai/agent-message-queue/commit/0a8d235cff20950a171a78dc67a07c16680b14e6))

## [0.337.0](https://github.com/avivsinai/agent-message-queue/compare/v0.336.2...v0.337.0) (2026-12-31)


### Features

* **board:** show the Inbox as rows with one open item ([#3275](https://github.com/avivsinai/agent-message-queue/issues/3275)) ([e0ee45e](https://github.com/avivsinai/agent-message-queue/commit/e0ee45e9b039abdff0e45a185212cf9180b7b35a))
* **launch:** preflight Claude exit during close ([#3231](https://github.com/avivsinai/agent-message-queue/issues/3231)) ([ed45213](https://github.com/avivsinai/agent-message-queue/commit/ed452139040c71bf332f936ade2c564040d66601))


### Bug Fixes

* **board:** accept owner actions after a failed amq version read at start ([#3274](https://github.com/avivsinai/agent-message-queue/issues/3274)) ([5860a7c](https://github.com/avivsinai/agent-message-queue/commit/5860a7c561bb461fb15eacd24df93724123a7eee))
* **push:** notify for new requests when one mailbox folder cannot be read ([#3273](https://github.com/avivsinai/agent-message-queue/issues/3273)) ([7cbd9ef](https://github.com/avivsinai/agent-message-queue/commit/7cbd9ef47024363ff494543cdc8ad4819687ca21))

## [0.336.2](https://github.com/avivsinai/agent-message-queue/compare/v0.336.1...v0.336.2) (2026-12-31)


### Bug Fixes

* **launch:** name refused arguments and wrapper files without their values ([#3264](https://github.com/avivsinai/agent-message-queue/issues/3264)) ([a14a552](https://github.com/avivsinai/agent-message-queue/commit/a14a552ec46f52a1d3299ad0aedc868a75f90341))
* **push:** keep scans on time and retry only outstanding requests ([#3270](https://github.com/avivsinai/agent-message-queue/issues/3270)) ([951b7f3](https://github.com/avivsinai/agent-message-queue/commit/951b7f334812ca5f127d1aa035f2f184a0ce05c5))

## [0.336.1](https://github.com/avivsinai/agent-message-queue/compare/v0.336.0...v0.336.1) (2026-12-31)


### Bug Fixes

* **board:** accept stale derived summaries after upgrades ([#3267](https://github.com/avivsinai/agent-message-queue/issues/3267)) ([48d6348](https://github.com/avivsinai/agent-message-queue/commit/48d6348e503ff07f1aac6833c30cfbe4b606dc2d))

## [0.336.0](https://github.com/avivsinai/agent-message-queue/compare/v0.335.0...v0.336.0) (2026-12-31)


### Features

* **board:** aggregate multi-host usage snapshots in Cost view ([#3236](https://github.com/avivsinai/agent-message-queue/issues/3236)) ([#3242](https://github.com/avivsinai/agent-message-queue/issues/3242)) ([9e524d6](https://github.com/avivsinai/agent-message-queue/commit/9e524d60369dded6494d54fadcca3a089b1bbb12))
* **board:** approve saved team requests from inbox ([#3260](https://github.com/avivsinai/agent-message-queue/issues/3260)) ([a9d062c](https://github.com/avivsinai/agent-message-queue/commit/a9d062c3cf83470ebe0c5bd85ffe1a90033d4780))
* **launch:** restore saved teams after a terminal crash ([#3208](https://github.com/avivsinai/agent-message-queue/issues/3208)) ([a5ad79f](https://github.com/avivsinai/agent-message-queue/commit/a5ad79f6487498acc6bdd4e832c10395c7d1e2a0))
* **launch:** resume an approved team from the coordinator ([#3207](https://github.com/avivsinai/agent-message-queue/issues/3207)) ([41fece4](https://github.com/avivsinai/agent-message-queue/commit/41fece450ee933c33fd0f255f6ab309b0ca5e837))


### Bug Fixes

* **board:** serialize team request withdrawal with approval ([#3263](https://github.com/avivsinai/agent-message-queue/issues/3263)) ([ae87348](https://github.com/avivsinai/agent-message-queue/commit/ae87348d02e40d168ef191c3910dd74f01b362c3))
* **wake:** ring the reminder on time after the clock is set back ([#3255](https://github.com/avivsinai/agent-message-queue/issues/3255)) ([cfe079e](https://github.com/avivsinai/agent-message-queue/commit/cfe079eda7e2eeac1a32eac808d5ed09e20e4481))

## [0.335.0](https://github.com/avivsinai/agent-message-queue/compare/v0.334.0...v0.335.0) (2026-12-31)


### Features

* **plan:** compute deterministic work advice ([#3248](https://github.com/avivsinai/agent-message-queue/issues/3248)) ([4c1f6e9](https://github.com/avivsinai/agent-message-queue/commit/4c1f6e972ab544a8b4f1df0888c3aee5c85bd181))


### Bug Fixes

* **board:** open cold serve from stored projection ([#3251](https://github.com/avivsinai/agent-message-queue/issues/3251)) ([ca4793a](https://github.com/avivsinai/agent-message-queue/commit/ca4793a702671b64c555b9d21ff9029631a524f9))
* **wake:** hold doorbells when terminal read times differ ([#3233](https://github.com/avivsinai/agent-message-queue/issues/3233)) ([f3b616c](https://github.com/avivsinai/agent-message-queue/commit/f3b616c4c4ef91aa30cc459bbc3e8a3674f35697))

## [0.334.0](https://github.com/avivsinai/agent-message-queue/compare/v0.333.0...v0.334.0) (2026-12-31)


### Features

* **board:** show the passkey step of a one-way answer before and while it runs ([#3246](https://github.com/avivsinai/agent-message-queue/issues/3246)) ([4ff9e03](https://github.com/avivsinai/agent-message-queue/commit/4ff9e0325f961d5ca5bbb3742f181fb157d36346))
* **push:** notify owners of waiting AMQ requests ([#3228](https://github.com/avivsinai/agent-message-queue/issues/3228)) ([8d1f9a9](https://github.com/avivsinai/agent-message-queue/commit/8d1f9a9b9bbe5f6c76197c3427543eeed39833fd))


### Performance Improvements

* **board:** answer model reports from a stored usage reading ([#3245](https://github.com/avivsinai/agent-message-queue/issues/3245)) ([18dabff](https://github.com/avivsinai/agent-message-queue/commit/18dabff26e9987687b33c3609f0f42364b933c5a))

## [0.333.0](https://github.com/avivsinai/agent-message-queue/compare/v0.332.0...v0.333.0) (2026-12-31)


### Features

* **board:** choose an answer first, then send it with one button ([#3198](https://github.com/avivsinai/agent-message-queue/issues/3198)) ([8ed0c0b](https://github.com/avivsinai/agent-message-queue/commit/8ed0c0bd76c35d3c47e491d96258dbfd4cf683de))
* **board:** deny permission prompts of launched Claude seats ([#3220](https://github.com/avivsinai/agent-message-queue/issues/3220)) ([507a24d](https://github.com/avivsinai/agent-message-queue/commit/507a24d89ee81b1593ce3e88e97e077015a153fd))
* **board:** name the model that did and reviewed each task ([#3239](https://github.com/avivsinai/agent-message-queue/issues/3239)) ([cc9687b](https://github.com/avivsinai/agent-message-queue/commit/cc9687b2f5e03c15863922ac4b4aa09571598d04))
* **board:** say on Work why the page is empty and list shipped cards in a Done tab ([#3235](https://github.com/avivsinai/agent-message-queue/issues/3235)) ([d57233d](https://github.com/avivsinai/agent-message-queue/commit/d57233d4804feb58a8cb0bf92247239f8f0b0766))


### Bug Fixes

* **wake:** explain how external Claude Code chats can receive mail alerts ([#3240](https://github.com/avivsinai/agent-message-queue/issues/3240)) ([9aa23c4](https://github.com/avivsinai/agent-message-queue/commit/9aa23c41d327a338745339704eceea6d06bbd792))

## [0.332.0](https://github.com/avivsinai/agent-message-queue/compare/v0.331.0...v0.332.0) (2026-12-31)


### Features

* **board:** make Health and Teams say who must act ([#3221](https://github.com/avivsinai/agent-message-queue/issues/3221)) ([06f8faa](https://github.com/avivsinai/agent-message-queue/commit/06f8faaeed925168be094201c5b7b9fcb2f1a6fc))
* **board:** show what is left in each plan first and one row per rule ([#3215](https://github.com/avivsinai/agent-message-queue/issues/3215)) ([9e8c4f6](https://github.com/avivsinai/agent-message-queue/commit/9e8c4f670aa8ff34c4f71f4fab1db3ccc379cdbb))


### Bug Fixes

* **board:** say "Waits for you" only when the owner must act ([#3238](https://github.com/avivsinai/agent-message-queue/issues/3238)) ([6100c57](https://github.com/avivsinai/agent-message-queue/commit/6100c57885943436b0360a31b9cbbd084377dace))

## [0.331.0](https://github.com/avivsinai/agent-message-queue/compare/v0.330.0...v0.331.0) (2026-12-31)


### Features

* **board:** open request cards from owner links ([#3205](https://github.com/avivsinai/agent-message-queue/issues/3205)) ([0ee7f75](https://github.com/avivsinai/agent-message-queue/commit/0ee7f750dae072f54936c4cf1e4fc88eca1175f0))
* **wake:** report whether the seat terminal was read after AMQ's last write ([#3209](https://github.com/avivsinai/agent-message-queue/issues/3209)) ([c205c8a](https://github.com/avivsinai/agent-message-queue/commit/c205c8abaae6240dee292e2a36e7819e5113cd28))

## [0.330.0](https://github.com/avivsinai/agent-message-queue/compare/v0.329.0...v0.330.0) (2026-12-31)


### Features

* **board:** let task exports request a refresh after a chosen age ([#3224](https://github.com/avivsinai/agent-message-queue/issues/3224)) ([e2ce918](https://github.com/avivsinai/agent-message-queue/commit/e2ce9185816b0515fd0270958785c1c19df6905f)), closes [#3223](https://github.com/avivsinai/agent-message-queue/issues/3223)


### Performance Improvements

* **board:** skip unrelated views when exporting task activity ([#3226](https://github.com/avivsinai/agent-message-queue/issues/3226)) ([58f6edc](https://github.com/avivsinai/agent-message-queue/commit/58f6edc495cd8a8ca6635cb1063e8d7c1edcda74)), closes [#3225](https://github.com/avivsinai/agent-message-queue/issues/3225)

## [0.329.0](https://github.com/avivsinai/agent-message-queue/compare/v0.328.0...v0.329.0) (2026-12-31)


### Features

* **board:** show the Work page with each card in the column of its stage ([#3193](https://github.com/avivsinai/agent-message-queue/issues/3193)) ([0a7b9a2](https://github.com/avivsinai/agent-message-queue/commit/0a7b9a21b89f54e5ebd50648d3ec840304bf990e))

## [0.328.0](https://github.com/avivsinai/agent-message-queue/compare/v0.327.0...v0.328.0) (2026-12-30)


### Bug Fixes

* **bridge:** report cancelled invitations ([#3197](https://github.com/avivsinai/agent-message-queue/issues/3197)) ([67f8440](https://github.com/avivsinai/agent-message-queue/commit/67f844007001f4a2b3d60e24a852a07db51a65fb))
* **dispatch:** record merged finishes as deliveries ([#3191](https://github.com/avivsinai/agent-message-queue/issues/3191)) ([cd9b0bd](https://github.com/avivsinai/agent-message-queue/commit/cd9b0bd7a592d71cad3d5c47b33471596fd4bec7))

## [0.327.0](https://github.com/avivsinai/agent-message-queue/compare/v0.326.0...v0.327.0) (2026-12-30)


### Features

* **board:** add tokenless passkey inbox link ([#3188](https://github.com/avivsinai/agent-message-queue/issues/3188)) ([66cbf88](https://github.com/avivsinai/agent-message-queue/commit/66cbf883bdfc96e9394aaf64171710ce3fe136e3))
* **door:** add disable_dynamic_registration and isolate OAuth rate limiters ([#3199](https://github.com/avivsinai/agent-message-queue/issues/3199)) ([c75cdc1](https://github.com/avivsinai/agent-message-queue/commit/c75cdc107f3810d399435be3559b49590fd7021a))


### Bug Fixes

* **link:** let a relay behind a local proxy serve all its members ([#3202](https://github.com/avivsinai/agent-message-queue/issues/3202)) ([634a55a](https://github.com/avivsinai/agent-message-queue/commit/634a55a07acc23618680c473adc3a03c2831c715))

## [0.326.0](https://github.com/avivsinai/agent-message-queue/compare/v0.325.0...v0.326.0) (2026-12-30)


### Bug Fixes

* **board:** publish model quality history ([#3184](https://github.com/avivsinai/agent-message-queue/issues/3184)) ([ad9d465](https://github.com/avivsinai/agent-message-queue/commit/ad9d4659fd41eb94a4fd7ceb32948f373fe4be16))

## [0.325.0](https://github.com/avivsinai/agent-message-queue/compare/v0.324.0...v0.325.0) (2026-12-30)


### Features

* **bridge:** pair a laptop through a pinned relay with one invitation ([#3185](https://github.com/avivsinai/agent-message-queue/issues/3185)) ([ba4aa3e](https://github.com/avivsinai/agent-message-queue/commit/ba4aa3ea5a193a99c6fa3c0be65302ac438d1f84))

## [0.324.0](https://github.com/avivsinai/agent-message-queue/compare/v0.323.0...v0.324.0) (2026-12-30)


### Features

* **board:** report first containing release ([#3189](https://github.com/avivsinai/agent-message-queue/issues/3189)) ([129c86a](https://github.com/avivsinai/agent-message-queue/commit/129c86a2c64594e21cccc92453512988ad0882e0))
* **board:** show a green Live light and one menu frame on every page ([#3187](https://github.com/avivsinai/agent-message-queue/issues/3187)) ([38085bb](https://github.com/avivsinai/agent-message-queue/commit/38085bbb25207a53c7a279edee733223b93a2cc4))


### Bug Fixes

* **board:** accept wrapped non-ancestor exits ([#3190](https://github.com/avivsinai/agent-message-queue/issues/3190)) ([82d5cc8](https://github.com/avivsinai/agent-message-queue/commit/82d5cc8be5d5ab260f57fbc1e20ca70d9a9889b7))

## [0.323.0](https://github.com/avivsinai/agent-message-queue/compare/v0.322.0...v0.323.0) (2026-12-30)


### Features

* **door:** add static OAuth clients, scope support, and MCP tool annotations ([#3183](https://github.com/avivsinai/agent-message-queue/issues/3183)) ([ca23a67](https://github.com/avivsinai/agent-message-queue/commit/ca23a67862b7c7706c6ffc77a8edf93a7491f90f))

## [0.322.0](https://github.com/avivsinai/agent-message-queue/compare/v0.321.0...v0.322.0) (2026-12-30)


### Features

* **dispatch:** expose task priority and estimate warnings ([#3179](https://github.com/avivsinai/agent-message-queue/issues/3179)) ([e22eb8f](https://github.com/avivsinai/agent-message-queue/commit/e22eb8f908812c7219ea1b37f9d065b84969cfee))
* **link:** enforce TLS 1.3 with X25519MLKEM768 in amq-door and amq-link ([#3178](https://github.com/avivsinai/agent-message-queue/issues/3178)) ([69ececa](https://github.com/avivsinai/agent-message-queue/commit/69ececa997efcab59f2c99c1d844204fb473f176))


### Bug Fixes

* **board:** retain valid retro delivery history ([#3171](https://github.com/avivsinai/agent-message-queue/issues/3171)) ([efdaaac](https://github.com/avivsinai/agent-message-queue/commit/efdaaacf4159b4d5ae38e66d60866d8c7aee7938))

## [0.321.0](https://github.com/avivsinai/agent-message-queue/compare/v0.320.3...v0.321.0) (2026-12-30)


### Features

* **board:** show agent requests as current work ([#3169](https://github.com/avivsinai/agent-message-queue/issues/3169)) ([ebe2c21](https://github.com/avivsinai/agent-message-queue/commit/ebe2c218448757d8f21c2076aabdb9fcdddd0779))
* **board:** show the load of the whole computer in Status ([#3173](https://github.com/avivsinai/agent-message-queue/issues/3173)) ([97451c5](https://github.com/avivsinai/agent-message-queue/commit/97451c528debb1e0903935363d543c5860564e1b))


### Bug Fixes

* **board:** serve prints nothing for a good refresh and reuses held evidence ([#3172](https://github.com/avivsinai/agent-message-queue/issues/3172)) ([30c10d7](https://github.com/avivsinai/agent-message-queue/commit/30c10d7c56577698a762dde68c775eb8645db68d))

## [0.320.3](https://github.com/avivsinai/agent-message-queue/compare/v0.320.2...v0.320.3) (2026-12-30)


### Bug Fixes

* **cli:** owner watch closes a request when only the base root's mail was not read ([#3167](https://github.com/avivsinai/agent-message-queue/issues/3167)) ([8492c8d](https://github.com/avivsinai/agent-message-queue/commit/8492c8d3b45a61c14e18a6bbd80262b7f2c0f7fe))

## [0.320.2](https://github.com/avivsinai/agent-message-queue/compare/v0.320.1...v0.320.2) (2026-12-30)


### Bug Fixes

* **board:** allow owner answers beside old unresolved mail ([#3166](https://github.com/avivsinai/agent-message-queue/issues/3166)) ([8ebd231](https://github.com/avivsinai/agent-message-queue/commit/8ebd231377727cfa41f05229f7f5067bb46547fb))

## [0.320.1](https://github.com/avivsinai/agent-message-queue/compare/v0.320.0...v0.320.1) (2026-12-30)


### Bug Fixes

* **remote:** the phone shows the same owner requests as amq owner list ([#3164](https://github.com/avivsinai/agent-message-queue/issues/3164)) ([2aa3d3c](https://github.com/avivsinai/agent-message-queue/commit/2aa3d3ca761f9c21907b48e650e6d33c2f53aa05))

## [0.320.0](https://github.com/avivsinai/agent-message-queue/compare/v0.319.0...v0.320.0) (2026-12-30)


### Features

* **cli:** amq owner watch prints each change to what waits on the owner ([#3158](https://github.com/avivsinai/agent-message-queue/issues/3158)) ([8e2f8a7](https://github.com/avivsinai/agent-message-queue/commit/8e2f8a7596b671e6e37d9e6de89f39945989d24d))

## [0.319.0](https://github.com/avivsinai/agent-message-queue/compare/v0.318.0...v0.319.0) (2026-12-30)


### Features

* **wake:** mark the tab of a seat that waits on the owner ([#3159](https://github.com/avivsinai/agent-message-queue/issues/3159)) ([0bed00f](https://github.com/avivsinai/agent-message-queue/commit/0bed00f30bbd4a6afd07dd32fd71b3c8fb304cac))

## [0.318.0](https://github.com/avivsinai/agent-message-queue/compare/v0.317.0...v0.318.0) (2026-12-29)


### Features

* **coop:** hold the doorbell while Grok reports an open prompt ([#3103](https://github.com/avivsinai/agent-message-queue/issues/3103)) ([f5dc0f1](https://github.com/avivsinai/agent-message-queue/commit/f5dc0f1db91b204ef7d5adda8d20408b43e4523f))

## [0.317.0](https://github.com/avivsinai/agent-message-queue/compare/v0.316.0...v0.317.0) (2026-12-29)


### Features

* **dispatch:** an epic or a blocked task does not stop the next task ([#3155](https://github.com/avivsinai/agent-message-queue/issues/3155)) ([a03a6b7](https://github.com/avivsinai/agent-message-queue/commit/a03a6b76daa256261dd3843a8067fc86c1a78a74))

## [0.316.0](https://github.com/avivsinai/agent-message-queue/compare/v0.315.0...v0.316.0) (2026-12-29)


### Features

* **cli:** amq owner answer answers a question that waits on the owner ([#3152](https://github.com/avivsinai/agent-message-queue/issues/3152)) ([2184ba7](https://github.com/avivsinai/agent-message-queue/commit/2184ba70dc4b48dea7bad0f21adaa4caf1acb2f0))

## [0.315.0](https://github.com/avivsinai/agent-message-queue/compare/v0.314.0...v0.315.0) (2026-12-29)


### Bug Fixes

* **cli:** thread open --owed-by finds an agent on another host ([#3148](https://github.com/avivsinai/agent-message-queue/issues/3148)) ([a16df90](https://github.com/avivsinai/agent-message-queue/commit/a16df90c5a7182e3c8188de0da04e0d56043fcf7))
* **launch:** never run one team in two containers at the same time ([#3117](https://github.com/avivsinai/agent-message-queue/issues/3117)) ([537d6dc](https://github.com/avivsinai/agent-message-queue/commit/537d6dcf5aa3b13f7eb8f9e569c4d21d627b427d))

## [0.314.0](https://github.com/avivsinai/agent-message-queue/compare/v0.313.0...v0.314.0) (2026-12-29)


### Features

* **acp-host:** support operator-owned local permission_policy in settings.json ([#3108](https://github.com/avivsinai/agent-message-queue/issues/3108)) ([38ede19](https://github.com/avivsinai/agent-message-queue/commit/38ede1927c3bcaa07f8e9c9505ad00b40335b23b)), closes [#3107](https://github.com/avivsinai/agent-message-queue/issues/3107)
* **launch:** add OpenCode seats through amq-acp ([#3109](https://github.com/avivsinai/agent-message-queue/issues/3109)) ([12c7259](https://github.com/avivsinai/agent-message-queue/commit/12c7259df33b27136d27c84909b7c1d08d276362)), closes [#3066](https://github.com/avivsinai/agent-message-queue/issues/3066)

## [0.313.0](https://github.com/avivsinai/agent-message-queue/compare/v0.312.0...v0.313.0) (2026-12-29)


### Features

* **cli:** the Stop hook reminds a seat once of a request it read and left unanswered ([#3097](https://github.com/avivsinai/agent-message-queue/issues/3097)) ([ca33811](https://github.com/avivsinai/agent-message-queue/commit/ca3381142d1bb1140693aaf49565db33ddacad93))
* **team:** give each coder its own harness and model with --coder ([#3139](https://github.com/avivsinai/agent-message-queue/issues/3139)) ([ae1fdef](https://github.com/avivsinai/agent-message-queue/commit/ae1fdef9a6a0504c0574290f5aaab0475f9a148a))


### Bug Fixes

* **launch:** say in team new and on the board why a launcher is not available ([#3135](https://github.com/avivsinai/agent-message-queue/issues/3135)) ([44b414b](https://github.com/avivsinai/agent-message-queue/commit/44b414b121a855721fce5aa7d7c68e4aba7a777a))
* **upgrade:** finish the download on a slow connection ([#3137](https://github.com/avivsinai/agent-message-queue/issues/3137)) ([9790856](https://github.com/avivsinai/agent-message-queue/commit/97908567c8b22f2660b4085801b58afa8eb503b3))
* **wake:** dialog hooks keep the seat's queue in a folder of another queue ([#3080](https://github.com/avivsinai/agent-message-queue/issues/3080)) ([752b60c](https://github.com/avivsinai/agent-message-queue/commit/752b60cf99c19e22786a08318ce589a30b286128))

## [0.312.0](https://github.com/avivsinai/agent-message-queue/compare/v0.311.0...v0.312.0) (2026-12-29)


### Features

* **bridge:** let a paired computer write to additional mailboxes ([#3133](https://github.com/avivsinai/agent-message-queue/issues/3133)) ([62c2cbd](https://github.com/avivsinai/agent-message-queue/commit/62c2cbdd26648dea6a1c03c5db9322442e18ef0c)), closes [#3065](https://github.com/avivsinai/agent-message-queue/issues/3065)
* **door:** run behind a proxy that ends HTTPS ([#3130](https://github.com/avivsinai/agent-message-queue/issues/3130)) ([e98819d](https://github.com/avivsinai/agent-message-queue/commit/e98819d58b82512703974a2c7a819f9f50121188))
* **release:** install amq-link with the Homebrew formula ([#3132](https://github.com/avivsinai/agent-message-queue/issues/3132)) ([a1e50f8](https://github.com/avivsinai/agent-message-queue/commit/a1e50f86669d1df77d9f8a7fd86c8d2a98bb7c4a))


### Bug Fixes

* **launch:** apply a launch plan that uses the default launcher ([#3128](https://github.com/avivsinai/agent-message-queue/issues/3128)) ([a2df945](https://github.com/avivsinai/agent-message-queue/commit/a2df945c774adc6d59e0c740b96d78cfa542848b))
* **launch:** say which launcher is not available and why ([#3131](https://github.com/avivsinai/agent-message-queue/issues/3131)) ([5950daa](https://github.com/avivsinai/agent-message-queue/commit/5950daa18d8ea46e629e81f00dc1b584d841a373))
* **setup:** find the Cursor CLI when another agent program is first on PATH ([#3127](https://github.com/avivsinai/agent-message-queue/issues/3127)) ([d05960e](https://github.com/avivsinai/agent-message-queue/commit/d05960e07f4286c9a2665e1b184a0afe5b8f3c05))

## [0.311.0](https://github.com/avivsinai/agent-message-queue/compare/v0.310.0...v0.311.0) (2026-12-29)


### Features

* **board:** export tasks and metrics from one published snapshot ([#3123](https://github.com/avivsinai/agent-message-queue/issues/3123)) ([ffa4258](https://github.com/avivsinai/agent-message-queue/commit/ffa4258bb93d16d3288a397d4f3b43903f3b212f)), closes [#3122](https://github.com/avivsinai/agent-message-queue/issues/3122)
* **cli:** amq owner list shows what waits on the owner in every session ([#3077](https://github.com/avivsinai/agent-message-queue/issues/3077)) ([8e73c79](https://github.com/avivsinai/agent-message-queue/commit/8e73c79519b19d2f3d9f428f58729bbf8856891e))
* **team:** make or refresh the board before the team new preview ([#3096](https://github.com/avivsinai/agent-message-queue/issues/3096)) ([816dd4f](https://github.com/avivsinai/agent-message-queue/commit/816dd4f307630f243ef854eda0d7b5b8bd6fcb9f))


### Bug Fixes

* **board:** export the tasks of a large project without a timeout ([#3126](https://github.com/avivsinai/agent-message-queue/issues/3126)) ([eb01e16](https://github.com/avivsinai/agent-message-queue/commit/eb01e1608aaa293821e0718946b58771f41ff8c5))
* **board:** refresh usage reports after a record write even if the next read fails ([#3124](https://github.com/avivsinai/agent-message-queue/issues/3124)) ([e13bde1](https://github.com/avivsinai/agent-message-queue/commit/e13bde146e69f09082c5b6d6f04cdf00ac6c52dd))
* **launch:** a seat declared fresh or disabled starts new under --resume-only ([#3119](https://github.com/avivsinai/agent-message-queue/issues/3119)) ([6f23bf3](https://github.com/avivsinai/agent-message-queue/commit/6f23bf3c1e616e27872c29c24620a37954f9e7f2))

## [0.310.0](https://github.com/avivsinai/agent-message-queue/compare/v0.309.0...v0.310.0) (2026-12-29)


### Features

* **board:** answer one-way questions on the phone with a passkey ([#3110](https://github.com/avivsinai/agent-message-queue/issues/3110)) ([fd74498](https://github.com/avivsinai/agent-message-queue/commit/fd74498cea31e3d73103b7c9ce43784246defbe4))
* **wake:** send the terminal notice through tmux to iTerm2 and Ghostty ([#3083](https://github.com/avivsinai/agent-message-queue/issues/3083)) ([46de641](https://github.com/avivsinai/agent-message-queue/commit/46de64152b264a473c5cc96d18bace6ead50af63))


### Bug Fixes

* **keepalive:** a check no longer starts a stopped Ghostty ([#3116](https://github.com/avivsinai/agent-message-queue/issues/3116)) ([667f444](https://github.com/avivsinai/agent-message-queue/commit/667f44466f189adffa5af77abaedbbd55b12194f))
* **launch:** find the queue of a managed session outside a project ([#3120](https://github.com/avivsinai/agent-message-queue/issues/3120)) ([0094d57](https://github.com/avivsinai/agent-message-queue/commit/0094d57293698b076865860b33dd87ccf08c8b85))
* **thread:** read bridged messages by ID so the board keeps thread history ([#3118](https://github.com/avivsinai/agent-message-queue/issues/3118)) ([5ac24c8](https://github.com/avivsinai/agent-message-queue/commit/5ac24c81b2e3ec9cb588ad0d8324870f49ace118))

## [0.309.0](https://github.com/avivsinai/agent-message-queue/compare/v0.308.0...v0.309.0) (2026-12-29)


### Features

* **board:** register a passkey once per computer on every system ([#3102](https://github.com/avivsinai/agent-message-queue/issues/3102)) ([ec3b840](https://github.com/avivsinai/agent-message-queue/commit/ec3b840987908dbbdb4aefc32bebe9740fc758be))
* **board:** show the agent how the owner proved an answer ([#3113](https://github.com/avivsinai/agent-message-queue/issues/3113)) ([2a93af0](https://github.com/avivsinai/agent-message-queue/commit/2a93af0043a155f092fcd719c62c9de991430c6b))
* **team:** create a team for a repository path in one step ([#3095](https://github.com/avivsinai/agent-message-queue/issues/3095)) ([6e96afc](https://github.com/avivsinai/agent-message-queue/commit/6e96afcb0f306a5cd5ea4b14366d3731a691f59d))


### Bug Fixes

* **board:** list only finished work as history and count each token once ([#3112](https://github.com/avivsinai/agent-message-queue/issues/3112)) ([e8e2040](https://github.com/avivsinai/agent-message-queue/commit/e8e2040f70fc21963b350403754a9df1dc9db9fb))
* **launch:** a dry run or read-only check no longer starts a stopped Ghostty ([#3069](https://github.com/avivsinai/agent-message-queue/issues/3069)) ([30b388c](https://github.com/avivsinai/agent-message-queue/commit/30b388c8a35e7b26b71208cbad50265a492d0bde))
* **launch:** name the way back when a session belongs to another host ([#3111](https://github.com/avivsinai/agent-message-queue/issues/3111)) ([da9530d](https://github.com/avivsinai/agent-message-queue/commit/da9530db82b7572ab496a1792c376bbe6984484d))

## [0.308.0](https://github.com/avivsinai/agent-message-queue/compare/v0.307.1...v0.308.0) (2026-12-29)


### Features

* **cli:** say where amq launch opens a new layout ([e044e79](https://github.com/avivsinai/agent-message-queue/commit/e044e7914fc668e3252cb7baa17f49cb1355386a))


### Bug Fixes

* **board:** name the next steps for a project of another queue ([e044e79](https://github.com/avivsinai/agent-message-queue/commit/e044e7914fc668e3252cb7baa17f49cb1355386a))
* **bridge:** couriers with saved dial commands no longer miss each other after an outage ([#3105](https://github.com/avivsinai/agent-message-queue/issues/3105)) ([4b125aa](https://github.com/avivsinai/agent-message-queue/commit/4b125aa1f8072f5dfb07fd72686796e34e91131d))
* **launch:** only the owner's terminal saves launch trust ([#3079](https://github.com/avivsinai/agent-message-queue/issues/3079)) ([24cad8a](https://github.com/avivsinai/agent-message-queue/commit/24cad8a163e9a7aa43c3826452b25b02492b7d96))
* **wake:** a dialog hook closes only its own session's or harness's marker ([#3081](https://github.com/avivsinai/agent-message-queue/issues/3081)) ([1cede75](https://github.com/avivsinai/agent-message-queue/commit/1cede758049e0b4caaa2ce2d793eb488cb110a66))

## [0.307.1](https://github.com/avivsinai/agent-message-queue/compare/v0.307.0...v0.307.1) (2026-12-29)


### Bug Fixes

* **board:** stop showing a usage limit as reached after its reset time ([#3101](https://github.com/avivsinai/agent-message-queue/issues/3101)) ([12fe600](https://github.com/avivsinai/agent-message-queue/commit/12fe600d18db932104125e85338794eaa7486187))
* **coop:** a Codex fork with options AMQ cannot read keeps the startup hold ([#3082](https://github.com/avivsinai/agent-message-queue/issues/3082)) ([2c456f5](https://github.com/avivsinai/agent-message-queue/commit/2c456f5b7d58307f3dc2e431f501192f4a73d28a))

## [0.307.0](https://github.com/avivsinai/agent-message-queue/compare/v0.306.2...v0.307.0) (2026-12-29)


### Features

* **launch:** amq launch --iterm-tab requests a tmux attach in a new iTerm tab ([#3078](https://github.com/avivsinai/agent-message-queue/issues/3078)) ([a1e8e2c](https://github.com/avivsinai/agent-message-queue/commit/a1e8e2c858cfeec7e0d3530ed02304a06712b76a))


### Bug Fixes

* **board:** hold stall notices for one pass after a service gap ([d6e7be6](https://github.com/avivsinai/agent-message-queue/commit/d6e7be672cf9f23edd11122692026ad8471ebfa9))
* **board:** show the messages of a team with no declared lead ([d37f5b1](https://github.com/avivsinai/agent-message-queue/commit/d37f5b12719ce22c2c8b2b17831a99aa261ef70c))
* **cli:** refuse a second answer to a decision question ([#3098](https://github.com/avivsinai/agent-message-queue/issues/3098)) ([5c4b26e](https://github.com/avivsinai/agent-message-queue/commit/5c4b26ed0083f2aae8ca3e47eabbf1cff1cb1acc))
* **skills:** amq-spec closes its approval gate after an answer in chat ([#3091](https://github.com/avivsinai/agent-message-queue/issues/3091)) ([d75f7a4](https://github.com/avivsinai/agent-message-queue/commit/d75f7a431a249cc22f33cbbee0c61edd1ee76c86))

## [0.306.2](https://github.com/avivsinai/agent-message-queue/compare/v0.306.1...v0.306.2) (2026-12-28)


### Features

* **board:** export live and historical per-task activity with tokens and duration (shipped in 0.306.1) ([#3087](https://github.com/avivsinai/agent-message-queue/issues/3087)) ([14b787e](https://github.com/avivsinai/agent-message-queue/commit/14b787e7fe48cb58f114a543cbc846b54c69ac97))


### Bug Fixes

* **doctor:** say how held owner messages are taken in ([#3090](https://github.com/avivsinai/agent-message-queue/issues/3090)) ([3e18347](https://github.com/avivsinai/agent-message-queue/commit/3e1834766628cf81f7649a9609ec186a4bdb5509))
* **link:** recognize a queue after its volume is mounted again (shipped in 0.306.1) ([#3086](https://github.com/avivsinai/agent-message-queue/issues/3086)) ([b54d2e6](https://github.com/avivsinai/agent-message-queue/commit/b54d2e62da08577251b33efc314ee685adfcb792))

## [0.306.1](https://github.com/avivsinai/agent-message-queue/compare/v0.306.0...v0.306.1) (2026-12-28)


### Bug Fixes

* **wake:** retry a held doorbell when the read that held it turns stale ([#3067](https://github.com/avivsinai/agent-message-queue/issues/3067)) ([30c5a66](https://github.com/avivsinai/agent-message-queue/commit/30c5a66b810e2ddbf4317d86f75ba5e9fb911c3d))

## [0.306.0](https://github.com/avivsinai/agent-message-queue/compare/v0.305.0...v0.306.0) (2026-12-28)


### Features

* **board:** order the Inbox team filters by waiting count ([6f77124](https://github.com/avivsinai/agent-message-queue/commit/6f771244076ede8360d2148064c12d239f3de6a2))
* **board:** send a signed answer at once ([#3063](https://github.com/avivsinai/agent-message-queue/issues/3063)) ([4b7acb8](https://github.com/avivsinai/agent-message-queue/commit/4b7acb81abd1da91b48879cd4254d5cbb6b443b1))


### Bug Fixes

* **board:** centre the state chip next to the team name ([6f77124](https://github.com/avivsinai/agent-message-queue/commit/6f771244076ede8360d2148064c12d239f3de6a2))
* **board:** one style for the Sources state words, grey when turned off ([6f77124](https://github.com/avivsinai/agent-message-queue/commit/6f771244076ede8360d2148064c12d239f3de6a2))
* **board:** refuse a signature on a question that changed after display ([#3070](https://github.com/avivsinai/agent-message-queue/issues/3070)) ([6724283](https://github.com/avivsinai/agent-message-queue/commit/67242838dca4ba4d14e5667c84552d7b4943aa61))

## [0.305.0](https://github.com/avivsinai/agent-message-queue/compare/v0.304.0...v0.305.0) (2026-12-28)


### Features

* **board:** serve the page on one private HTTPS proxy origin ([#3025](https://github.com/avivsinai/agent-message-queue/issues/3025)) ([55d67cd](https://github.com/avivsinai/agent-message-queue/commit/55d67cd90915cd966a4030a8ade87c4f265306c0))
* **setup:** amq setup --coordinator declares the coordinator seat and its role ([#3053](https://github.com/avivsinai/agent-message-queue/issues/3053)) ([af29a1d](https://github.com/avivsinai/agent-message-queue/commit/af29a1dabcc5797fffce29ce3b9a0209b1e870fc))
* **zap:** add disposable two-computer move demo ([#3060](https://github.com/avivsinai/agent-message-queue/issues/3060)) ([dbc8f6e](https://github.com/avivsinai/agent-message-queue/commit/dbc8f6eeb87b0708eb2681bc6e52691a62744dfc))


### Bug Fixes

* **cli:** deliver an owner's answer when the thread holds unrelated messages ([#3068](https://github.com/avivsinai/agent-message-queue/issues/3068)) ([94eb8ad](https://github.com/avivsinai/agent-message-queue/commit/94eb8ad0dd57867faf47a9dcf3da4ef9d3a05c7e))
* **cli:** make printed recovery commands pasteable ([#3057](https://github.com/avivsinai/agent-message-queue/issues/3057)) ([f6358cc](https://github.com/avivsinai/agent-message-queue/commit/f6358cc009bab5eb299a78f2940ecafb3ee1a4e9))
* **cli:** prevent duplicate owner decision replies ([#3061](https://github.com/avivsinai/agent-message-queue/issues/3061)) ([bb1a3d5](https://github.com/avivsinai/agent-message-queue/commit/bb1a3d5dddb00dbdaff99c3180700c0212292716))
* **gate:** say true things about auto mode, Codex and a second run ([#3054](https://github.com/avivsinai/agent-message-queue/issues/3054)) ([351e3e7](https://github.com/avivsinai/agent-message-queue/commit/351e3e76017a255170c11f85bf4dd2ed38f054bd))
* **setup:** resolve declared Pi executable alias in preview authority ([#3056](https://github.com/avivsinai/agent-message-queue/issues/3056)) ([be04290](https://github.com/avivsinai/agent-message-queue/commit/be04290d762e01396c07a64027df71e0dfc56ea0))

## [0.304.0](https://github.com/avivsinai/agent-message-queue/compare/v0.303.0...v0.304.0) (2026-12-28)


### Features

* **bridge:** exchange a signed agent list over a given connection ([#3033](https://github.com/avivsinai/agent-message-queue/issues/3033)) ([55f0cd8](https://github.com/avivsinai/agent-message-queue/commit/55f0cd8c975a8d8324ebe18ed9c52860d3e70aef))
* **bridge:** frame one local exchange with the link companion ([#3032](https://github.com/avivsinai/agent-message-queue/issues/3032)) ([caa1161](https://github.com/avivsinai/agent-message-queue/commit/caa116128d12ede93d9b747bd127054ddd150ca1))
* **bridge:** pair two machines with one interactive setup command ([#3042](https://github.com/avivsinai/agent-message-queue/issues/3042)) ([8689478](https://github.com/avivsinai/agent-message-queue/commit/868947805eacf0f4a697909465ce7e935224777e))
* **bridge:** use the link companion for paired mail and agent lookup ([#3041](https://github.com/avivsinai/agent-message-queue/issues/3041)) ([2fc4f2e](https://github.com/avivsinai/agent-message-queue/commit/2fc4f2ed16e36d4d5a4765d7fccadad2c69475b9))
* **door:** give one hosted mailbox five tools over HTTPS ([#3036](https://github.com/avivsinai/agent-message-queue/issues/3036)) ([cd4eb08](https://github.com/avivsinai/agent-message-queue/commit/cd4eb08a62463cc09578b859acc4ebdc5357f135))
* **door:** publish amq-door as a release asset ([#3047](https://github.com/avivsinai/agent-message-queue/issues/3047)) ([a9f761d](https://github.com/avivsinai/agent-message-queue/commit/a9f761d397377f33491a9612b508bf1a4e3a8126))
* **link:** carry a local exchange directly or through a private relay ([#3037](https://github.com/avivsinai/agent-message-queue/issues/3037)) ([ba8cf72](https://github.com/avivsinai/agent-message-queue/commit/ba8cf7214d2643f2e3f9e420b6a41f07bfb745f0))
* **link:** link each project of one computer on its own ([#3044](https://github.com/avivsinai/agent-message-queue/issues/3044)) ([c99edcd](https://github.com/avivsinai/agent-message-queue/commit/c99edcd8632d8e4f3a1e28c0e36e3b96715f5b75))
* **remote:** capture agy owner input ([#2740](https://github.com/avivsinai/agent-message-queue/issues/2740)) ([75754c1](https://github.com/avivsinai/agent-message-queue/commit/75754c145fc48ef5c7c93f5387dacc7584b395aa))
* **team:** an agent session can preview amq team new ([#3046](https://github.com/avivsinai/agent-message-queue/issues/3046)) ([fb6589a](https://github.com/avivsinai/agent-message-queue/commit/fb6589a339fbeb474666458a35a8b32eb9f87365))


### Bug Fixes

* **coop:** pin a Codex resume with the answer of the backend the seat runs on ([#3027](https://github.com/avivsinai/agent-message-queue/issues/3027)) ([cafd8ee](https://github.com/avivsinai/agent-message-queue/commit/cafd8ee3c0647aad4d74d950e08c788732900587))
* **launch:** name the session root in the wake check that a refusal prints ([#3048](https://github.com/avivsinai/agent-message-queue/issues/3048)) ([d7a5622](https://github.com/avivsinai/agent-message-queue/commit/d7a5622c9342dc94cbb6613032289300e930dab7))
* **launch:** settle a failed replacement after its tmux session or server ended ([#3045](https://github.com/avivsinai/agent-message-queue/issues/3045)) ([638d80a](https://github.com/avivsinai/agent-message-queue/commit/638d80ad493d95291b41b583dd164b3fda1cfd24))
* **launch:** settle a replacement whose pane ended before AMQ marked it ([#3035](https://github.com/avivsinai/agent-message-queue/issues/3035)) ([3edc221](https://github.com/avivsinai/agent-message-queue/commit/3edc2216704afa88536377ffc92f81f6e672d46f))
* **link:** warn when changing transport would stop mail to a host ([#3051](https://github.com/avivsinai/agent-message-queue/issues/3051)) ([8c088f6](https://github.com/avivsinai/agent-message-queue/commit/8c088f676433823b2ca5607ec6b4644a97f85c47))
* **release:** ship third-party license texts in every archive ([#3050](https://github.com/avivsinai/agent-message-queue/issues/3050)) ([365eb47](https://github.com/avivsinai/agent-message-queue/commit/365eb4792e2dca58dd44a6cde5700c6bcb19da53))
* **team:** check the repository folder again before team new creates the team ([#3021](https://github.com/avivsinai/agent-message-queue/issues/3021)) ([54d3b86](https://github.com/avivsinai/agent-message-queue/commit/54d3b869a4b4428b2a0451007d9a4be2d5f12793))
* **team:** let Ghostty, cmux and Rex start a team ([4d46cff](https://github.com/avivsinai/agent-message-queue/commit/4d46cff83f88bc28bbc50110038c6afa53b6522f))
* **team:** name both coordinators when team new finds two ([#3049](https://github.com/avivsinai/agent-message-queue/issues/3049)) ([6facdbc](https://github.com/avivsinai/agent-message-queue/commit/6facdbcc5f0d6610befb427616c8ce5620519d99))
* **wake:** a held startup notice says what to do ([#3043](https://github.com/avivsinai/agent-message-queue/issues/3043)) ([634ecc8](https://github.com/avivsinai/agent-message-queue/commit/634ecc8d5abb1e3ffe6720fbf9b8fbd3cf5fadc2))
* **wake:** name the queue root in each printed drain command ([#3052](https://github.com/avivsinai/agent-message-queue/issues/3052)) ([172e223](https://github.com/avivsinai/agent-message-queue/commit/172e2237c83a1e11b34651078f4ff2349769be4c))


### Dependencies

* bump actions/create-github-app-token from 3.4.0 to 3.5.0 ([#3039](https://github.com/avivsinai/agent-message-queue/issues/3039)) ([084e7e6](https://github.com/avivsinai/agent-message-queue/commit/084e7e67e430c0b2e2aee8a194bcff3159624a8d))
* bump github.com/coder/websocket in / ([#3038](https://github.com/avivsinai/agent-message-queue/issues/3038)) ([9999f5a](https://github.com/avivsinai/agent-message-queue/commit/9999f5aa5392bcb1f37b526c5f808ec99abb1503))
* bump golangci/golangci-lint-action from 9.3.0 to 10.0.0 ([#3040](https://github.com/avivsinai/agent-message-queue/issues/3040)) ([520663e](https://github.com/avivsinai/agent-message-queue/commit/520663e49b4490ba004917ed39e4b62809d1f1c5))

## [0.303.0](https://github.com/avivsinai/agent-message-queue/compare/v0.302.0...v0.303.0) (2026-12-27)


### Features

* **cli:** show message bodies in a read-only inbox list ([#3028](https://github.com/avivsinai/agent-message-queue/issues/3028)) ([bd253fd](https://github.com/avivsinai/agent-message-queue/commit/bd253fd127c5574ad38f842af8678db1e6e1a5e0))
* **instruction:** list a seat's own captured owner words ([#3008](https://github.com/avivsinai/agent-message-queue/issues/3008)) ([6ea800b](https://github.com/avivsinai/agent-message-queue/commit/6ea800b302599ddae344c21e8c15d6ddac7d8e1b))
* **instruction:** reserve context.owner_relay for owner relays ([#3018](https://github.com/avivsinai/agent-message-queue/issues/3018)) ([19ee012](https://github.com/avivsinai/agent-message-queue/commit/19ee012cb8ae9e2a0303403f526603d591bf9767))
* **team:** a coordinator home for teams in many repositories ([#3011](https://github.com/avivsinai/agent-message-queue/issues/3011)) ([32284fb](https://github.com/avivsinai/agent-message-queue/commit/32284fba134b09a6a459e0032c196c4272bbde14))


### Bug Fixes

* **board:** keep checking blocked work when unread mail has no expired lease ([#3009](https://github.com/avivsinai/agent-message-queue/issues/3009)) ([68e84be](https://github.com/avivsinai/agent-message-queue/commit/68e84be7ea61469a6e115673d972e7c38aa4645c))
* **board:** keep the keyboard focus when a seat's details close ([#3005](https://github.com/avivsinai/agent-message-queue/issues/3005)) ([883a508](https://github.com/avivsinai/agent-message-queue/commit/883a508f60368c02b4b1d60bb24a2e9ba8d6ca8b))
* **board:** say not set up for a missing source and show the session of equal names ([#3031](https://github.com/avivsinai/agent-message-queue/issues/3031)) ([351e070](https://github.com/avivsinai/agent-message-queue/commit/351e0709f3e4683a563e04d1920f3999f00c23fd))
* **bridge:** ask again for the empty-ledger waiver after a self-upgrade ([#3012](https://github.com/avivsinai/agent-message-queue/issues/3012)) ([25b72f0](https://github.com/avivsinai/agent-message-queue/commit/25b72f0540225f1a934f1f7b95e66e9877cb390f))
* **bridge:** read and write both halves of a pairing under one lock ([#3030](https://github.com/avivsinai/agent-message-queue/issues/3030)) ([c32c794](https://github.com/avivsinai/agent-message-queue/commit/c32c79451e80a510970b0630964d056f3c3c2b52))
* **launch:** give advice that amq launch accepts when the pinned root differs ([#3017](https://github.com/avivsinai/agent-message-queue/issues/3017)) ([06d6662](https://github.com/avivsinai/agent-message-queue/commit/06d66629f592efef8f8bec10a8b0b6d83b3ddef3))
* **launch:** replace a resumed Cursor agent and show a settled seat as ended ([#3029](https://github.com/avivsinai/agent-message-queue/issues/3029)) ([a646bc9](https://github.com/avivsinai/agent-message-queue/commit/a646bc979ce46b136b20740bcbe82707f9476cfc))
* **remote:** accept the completion of a large edit ([#3016](https://github.com/avivsinai/agent-message-queue/issues/3016)) ([f26167b](https://github.com/avivsinai/agent-message-queue/commit/f26167bf08c1b06a64a87a62a3d7058010693343))
* **team:** team new lists every missing setup step in one run ([#3020](https://github.com/avivsinai/agent-message-queue/issues/3020)) ([c9d156a](https://github.com/avivsinai/agent-message-queue/commit/c9d156a89e3bd8ccf38c97ef27d7de8b3a8c79fc))
* **zap:** show the registered root in pause, resume and status ([#3014](https://github.com/avivsinai/agent-message-queue/issues/3014)) ([fda3dbc](https://github.com/avivsinai/agent-message-queue/commit/fda3dbcd6d3e0196506a9684c12f324fb04cafd1))


### Performance Improvements

* **board:** share withdrawal advice across silent requests in one check ([#3010](https://github.com/avivsinai/agent-message-queue/issues/3010)) ([c62eec6](https://github.com/avivsinai/agent-message-queue/commit/c62eec6199d84a37ba6b4f0a8a818c629944e0e5))

## [0.302.0](https://github.com/avivsinai/agent-message-queue/compare/v0.301.0...v0.302.0) (2026-12-27)


### Bug Fixes

* **launch:** start an ended agent again with one named command ([#2997](https://github.com/avivsinai/agent-message-queue/issues/2997)) ([6c220ec](https://github.com/avivsinai/agent-message-queue/commit/6c220ec637bacd0cd83fc2094da64fb00bd76b24))
* **team:** replace a queue root that ends with a slash after its team ended ([#3002](https://github.com/avivsinai/agent-message-queue/issues/3002)) ([3323ca5](https://github.com/avivsinai/agent-message-queue/commit/3323ca57e15b6efd54817ee2c84cde262d1c147a))

## [0.301.0](https://github.com/avivsinai/agent-message-queue/compare/v0.300.0...v0.301.0) (2026-12-27)


### Features

* **board:** one page layout for Inbox, Teams, Rules, Usage and Health ([#2933](https://github.com/avivsinai/agent-message-queue/issues/2933)) ([4e305bc](https://github.com/avivsinai/agent-message-queue/commit/4e305bc1aec0e5019f5b371011c568a78f14e416))


### Bug Fixes

* **team:** an ended team closes and frees its project for the next team ([#2995](https://github.com/avivsinai/agent-message-queue/issues/2995)) ([e9b2109](https://github.com/avivsinai/agent-message-queue/commit/e9b210989d9848a7c62379c1e2b9691e4cf8b507))

## [0.300.0](https://github.com/avivsinai/agent-message-queue/compare/v0.299.0...v0.300.0) (2026-12-27)


### Features

* **session:** amq session remove archives a finished team folder ([#2944](https://github.com/avivsinai/agent-message-queue/issues/2944)) ([a556ba8](https://github.com/avivsinai/agent-message-queue/commit/a556ba889521906be78dac1aa9ba415641106ec4))


### Bug Fixes

* **board:** keep the watcher alive when it upgrades itself after --init ([#2996](https://github.com/avivsinai/agent-message-queue/issues/2996)) ([50b09c5](https://github.com/avivsinai/agent-message-queue/commit/50b09c5862123bc960859cd5c98a858814b7b0c6))
* **board:** team new accepts the mailboxes that a session always has ([#2994](https://github.com/avivsinai/agent-message-queue/issues/2994)) ([c6941a3](https://github.com/avivsinai/agent-message-queue/commit/c6941a30ea9fdd05f1d6301285096e5dfad0dd1e))
* **launch:** end a team after its tmux server restarted ([#2998](https://github.com/avivsinai/agent-message-queue/issues/2998)) ([2788445](https://github.com/avivsinai/agent-message-queue/commit/278844534ff9fc65e763e0b66dfcdd30c57736fd))
* **launch:** seat add and team new report an agent that ends at once ([#2993](https://github.com/avivsinai/agent-message-queue/issues/2993)) ([9c54f82](https://github.com/avivsinai/agent-message-queue/commit/9c54f82324ffdbd6ccfc277d447f3ef6454d78a2))
* **remote:** no advice for a new queue at any depth below a waiting folder ([#2991](https://github.com/avivsinai/agent-message-queue/issues/2991)) ([fd2172f](https://github.com/avivsinai/agent-message-queue/commit/fd2172f4ebe7b9e302bb359eae72b11a47387e19))


### Performance Improvements

* **board:** read transcripts in a short-lived child of the watcher ([#2992](https://github.com/avivsinai/agent-message-queue/issues/2992)) ([6156ac9](https://github.com/avivsinai/agent-message-queue/commit/6156ac9648fdf23573ed7ee66c400faf61002b1a))

## [0.299.0](https://github.com/avivsinai/agent-message-queue/compare/v0.298.0...v0.299.0) (2026-12-26)


### Bug Fixes

* **board:** name the way that works when a project has no queue root ([#2988](https://github.com/avivsinai/agent-message-queue/issues/2988)) ([5bbdf2b](https://github.com/avivsinai/agent-message-queue/commit/5bbdf2bc9dfd8fa6265b331530ced7c84d4ab48e))
* **board:** show in the metrics export how many tasks it leaves out ([#2985](https://github.com/avivsinai/agent-message-queue/issues/2985)) ([920a9ef](https://github.com/avivsinai/agent-message-queue/commit/920a9ef9b36a6fc489a37778a4249b448d7a85b3))
* **launch:** report a program that ends right after its start ([#2979](https://github.com/avivsinai/agent-message-queue/issues/2979)) ([aa5faf4](https://github.com/avivsinai/agent-message-queue/commit/aa5faf4307c304bfdaaa5fdec81c0b529ff33401))
* **remote:** do not advise a new queue below a folder that waits for one ([#2983](https://github.com/avivsinai/agent-message-queue/issues/2983)) ([57fc00a](https://github.com/avivsinai/agent-message-queue/commit/57fc00a7dcb4af1568b191f0ea7dd697e4637c54))
* **remote:** keep each value of a stored profile unchanged ([#2987](https://github.com/avivsinai/agent-message-queue/issues/2987)) ([8d57d74](https://github.com/avivsinai/agent-message-queue/commit/8d57d745c49f3d8a175b79aa7fd689dca9c368aa))
* **remote:** keep the other fields of a machine agent's profile ([#2982](https://github.com/avivsinai/agent-message-queue/issues/2982)) ([9acb7fb](https://github.com/avivsinai/agent-message-queue/commit/9acb7fb3fce4c23c3463883bd9c6ae854a2ad419))
* **setup:** never replace or half use an existing .amqrc ([#2978](https://github.com/avivsinai/agent-message-queue/issues/2978)) ([2611bc2](https://github.com/avivsinai/agent-message-queue/commit/2611bc2c9959f28b3a5e5041d15ae2a83b4a4f21))
* **windows:** recognize the same folder under two paths ([#2986](https://github.com/avivsinai/agent-message-queue/issues/2986)) ([f4ff6a1](https://github.com/avivsinai/agent-message-queue/commit/f4ff6a1ac5bf600c2ce40c7c17f2607e75ddc09d))
* **zap:** a refused pull names only what pull can do ([#2984](https://github.com/avivsinai/agent-message-queue/issues/2984)) ([369cc4c](https://github.com/avivsinai/agent-message-queue/commit/369cc4c6037dce172236fac488c75f3b21aa2929))
* **zap:** let a cancelled first push bind nothing ([#2976](https://github.com/avivsinai/agent-message-queue/issues/2976)) ([e44a4b7](https://github.com/avivsinai/agent-message-queue/commit/e44a4b71ac21d114c207498a5d7fd5fbec0ad802))
* **zap:** name the true cause and step in rare refusals ([#2989](https://github.com/avivsinai/agent-message-queue/issues/2989)) ([633e79e](https://github.com/avivsinai/agent-message-queue/commit/633e79e14bdaae4a41646a8f0afacd1c71288fb0))


### Performance Improvements

* **pi:** do less work while the seat is idle ([#2981](https://github.com/avivsinai/agent-message-queue/issues/2981)) ([0e0aa54](https://github.com/avivsinai/agent-message-queue/commit/0e0aa54c0ac0b83a9aeae306ae3806f3d7b6ce2f))

## [0.298.0](https://github.com/avivsinai/agent-message-queue/compare/v0.297.0...v0.298.0) (2026-12-26)


### Features

* **cli:** show the agent rules in amq --help and command help ([#2965](https://github.com/avivsinai/agent-message-queue/issues/2965)) ([b19e712](https://github.com/avivsinai/agent-message-queue/commit/b19e71202847436a73206975cf7df278574b5f8e))
* **monitor:** recover filesystem notifications with bounded backoff ([#2973](https://github.com/avivsinai/agent-message-queue/issues/2973)) ([0b82680](https://github.com/avivsinai/agent-message-queue/commit/0b82680f5d477b1e3d13f7dd1b1f2671819a994a))


### Bug Fixes

* **board:** count tasks without a model and keep the watcher running ([#2974](https://github.com/avivsinai/agent-message-queue/issues/2974)) ([74167e0](https://github.com/avivsinai/agent-message-queue/commit/74167e0fbbc99b7aaee53af4ae9b9ab9b490df91))
* **launch:** report at once that the program in a new pane ended ([#2960](https://github.com/avivsinai/agent-message-queue/issues/2960)) ([a3da367](https://github.com/avivsinai/agent-message-queue/commit/a3da36740a1fede1875482c6cf7344d8ec9848c1))
* **monitor:** deliver messages sooner after a file-watch error ([#2977](https://github.com/avivsinai/agent-message-queue/issues/2977)) ([5c4ea9a](https://github.com/avivsinai/agent-message-queue/commit/5c4ea9a45a0b478ed37b0b8188a4fb2829cfa3ea))
* **pi:** hold the doorbell while any question is open ([#2964](https://github.com/avivsinai/agent-message-queue/issues/2964)) ([df74754](https://github.com/avivsinai/agent-message-queue/commit/df747548b4c485512e0f64af6e40e8faaaaa409c))
* **remote:** refuse a folder that is not a queue ([#2975](https://github.com/avivsinai/agent-message-queue/issues/2975)) ([c5194e2](https://github.com/avivsinai/agent-message-queue/commit/c5194e26d90ad38f597277815906ee6c4186ffee))
* **setup:** refuse a first setup when another one chose the queue folder ([#2961](https://github.com/avivsinai/agent-message-queue/issues/2961)) ([2623b19](https://github.com/avivsinai/agent-message-queue/commit/2623b19c3ef64914aa4e4857e5fd6d200bb3f835))
* **zap:** let a first move start while another session asks for permission ([#2971](https://github.com/avivsinai/agent-message-queue/issues/2971)) ([d05c0d8](https://github.com/avivsinai/agent-message-queue/commit/d05c0d880a11b6c34d81f346991f77c65e923cd7))

## [0.297.0](https://github.com/avivsinai/agent-message-queue/compare/v0.296.0...v0.297.0) (2026-12-26)


### Features

* **board:** confirm trust when a model change asks for it ([#2936](https://github.com/avivsinai/agent-message-queue/issues/2936)) ([ad96180](https://github.com/avivsinai/agent-message-queue/commit/ad9618064e0968a4645dd5d6586e2b464df236eb))
* **board:** export published fleet metrics for monitoring ([#2968](https://github.com/avivsinai/agent-message-queue/issues/2968)) ([1749632](https://github.com/avivsinai/agent-message-queue/commit/17496321871f3d3981d38fb8872b7c3275e95efd)), closes [#2966](https://github.com/avivsinai/agent-message-queue/issues/2966)
* **pi:** deliver every urgent mail of a long turn at the next tool step ([#2940](https://github.com/avivsinai/agent-message-queue/issues/2940)) ([8805b33](https://github.com/avivsinai/agent-message-queue/commit/8805b33b4aba033686e23c686f098aaa334ad0a6))
* **zap:** move a project that used AMQ Remote ([#2941](https://github.com/avivsinai/agent-message-queue/issues/2941)) ([64e4869](https://github.com/avivsinai/agent-message-queue/commit/64e486928e09c5011baa6d9e28113d478243471c))


### Bug Fixes

* **board:** show a seat as off as soon as its process is proven gone ([#2934](https://github.com/avivsinai/agent-message-queue/issues/2934)) ([f8c80a4](https://github.com/avivsinai/agent-message-queue/commit/f8c80a42afbcf08b337d74ab2cb5055b668fbe15))
* **doctor:** offer no fix for a wake lock that is already removed ([#2952](https://github.com/avivsinai/agent-message-queue/issues/2952)) ([b52e464](https://github.com/avivsinai/agent-message-queue/commit/b52e464f6ce53fbb69e448b15c7730245d1466e5))
* **fsq:** give each atomic write its own temporary name ([#2942](https://github.com/avivsinai/agent-message-queue/issues/2942)) ([e470d50](https://github.com/avivsinai/agent-message-queue/commit/e470d50491885a7eab11e4e03d9818a2b708a8eb))
* **pi:** recognise the same chat after a restart in place ([#2950](https://github.com/avivsinai/agent-message-queue/issues/2950)) ([6a6f50f](https://github.com/avivsinai/agent-message-queue/commit/6a6f50fa04bff659b9c1b37f7b196926866e1095))
* **remote:** accept the queue path that a refused move prints ([#2963](https://github.com/avivsinai/agent-message-queue/issues/2963)) ([35e330f](https://github.com/avivsinai/agent-message-queue/commit/35e330fe99b6b6f1f155ea1373765f2d43383310))
* **remote:** the machine agent has a name in Buzz ([#2969](https://github.com/avivsinai/agent-message-queue/issues/2969)) ([140d74e](https://github.com/avivsinai/agent-message-queue/commit/140d74e1a706762d3eaa1f58c129d4d097827570))
* **remote:** use message names that a project move accepts ([#2956](https://github.com/avivsinai/agent-message-queue/issues/2956)) ([880924d](https://github.com/avivsinai/agent-message-queue/commit/880924d143d11793aa152d4bd9c0e1fa5c5b50f6))
* **setup:** keep an agent that registers during setup or launch ([#2949](https://github.com/avivsinai/agent-message-queue/issues/2949)) ([8daf864](https://github.com/avivsinai/agent-message-queue/commit/8daf8642125c01fc188d74a1c783bc90c048eedd))
* **setup:** name each agent that setup removes ([#2954](https://github.com/avivsinai/agent-message-queue/issues/2954)) ([841cc0f](https://github.com/avivsinai/agent-message-queue/commit/841cc0f92a455b8dc3a01e25a6ad4b491a3faf01))
* **setup:** refuse when another setup changed the declaration ([#2958](https://github.com/avivsinai/agent-message-queue/issues/2958)) ([fd39da7](https://github.com/avivsinai/agent-message-queue/commit/fd39da721672e5a123a15ed429797dfbde0c29c7))
* **test:** remove the scratch home after every test run ([#2939](https://github.com/avivsinai/agent-message-queue/issues/2939)) ([4218b1b](https://github.com/avivsinai/agent-message-queue/commit/4218b1be0d40d2077621d53dc46b44e19ac67491))
* **wake:** ask for the urgent line without the retry delay ([#2951](https://github.com/avivsinai/agent-message-queue/issues/2951)) ([d2a0309](https://github.com/avivsinai/agent-message-queue/commit/d2a0309a8016b9eec82e787908c4a03ec75c7cf4))
* **zap:** end a stopped move when the other computer comes back ([#2962](https://github.com/avivsinai/agent-message-queue/issues/2962)) ([29114fb](https://github.com/avivsinai/agent-message-queue/commit/29114fbdd17ba7d74f2553a8b209c1a91c8b2766))
* **zap:** let each slot command end and name the real cause ([#2953](https://github.com/avivsinai/agent-message-queue/issues/2953)) ([b7986ed](https://github.com/avivsinai/agent-message-queue/commit/b7986ed5933d6f7ad33cbc609bbfb4a79b2c9ff5))
* **zap:** make one command enough after a crash or a removed slot ([#2943](https://github.com/avivsinai/agent-message-queue/issues/2943)) ([841dbfd](https://github.com/avivsinai/agent-message-queue/commit/841dbfd59a1466a457e02609da3ce0c6c3ec2721))
* **zap:** name a command that works after a stopped move ([#2957](https://github.com/avivsinai/agent-message-queue/issues/2957)) ([9aaf11e](https://github.com/avivsinai/agent-message-queue/commit/9aaf11efa2dab794eb69fb58c2bfec78efefe53f))
* **zap:** name a working command on the computer that needs it ([#2955](https://github.com/avivsinai/agent-message-queue/issues/2955)) ([3a5c0e9](https://github.com/avivsinai/agent-message-queue/commit/3a5c0e9c44d626479dc333e308dc6fef2b3a76fb))
* **zap:** name the start step before an old answer is cleaned up ([#2959](https://github.com/avivsinai/agent-message-queue/issues/2959)) ([dfb9cb0](https://github.com/avivsinai/agent-message-queue/commit/dfb9cb0a68b4665fb6ef52a1aaa641cab3ae0585))


### Performance Improvements

* **board:** lower the watcher's memory peaks ([#2930](https://github.com/avivsinai/agent-message-queue/issues/2930)) ([35d3333](https://github.com/avivsinai/agent-message-queue/commit/35d33339c13f43aa96171d8fe471c52cc08b77d3))
* **board:** read one changed session file without a full history rebuild ([#2937](https://github.com/avivsinai/agent-message-queue/issues/2937)) ([5b6cacb](https://github.com/avivsinai/agent-message-queue/commit/5b6cacb787a76ed9a813946dd3a6c8054b6ec140))


### Dependencies

* bump golang.org/x/crypto from 0.61.0 to 0.62.0 ([#2946](https://github.com/avivsinai/agent-message-queue/issues/2946)) ([d7a1f67](https://github.com/avivsinai/agent-message-queue/commit/d7a1f67c0f5aeb6b440ae12f01697d4c8414780a))

## [0.296.0](https://github.com/avivsinai/agent-message-queue/compare/v0.295.0...v0.296.0) (2026-12-24)


### Features

* **launch:** reopen a closed embedded Codex seat with its saved conversation ([#2913](https://github.com/avivsinai/agent-message-queue/issues/2913)) ([f1578f9](https://github.com/avivsinai/agent-message-queue/commit/f1578f9f3808f4f71073178047865cd0cfbd88ec))
* **pi:** deliver urgent mail to a busy chat in a host application ([#2924](https://github.com/avivsinai/agent-message-queue/issues/2924)) ([fb0e4e5](https://github.com/avivsinai/agent-message-queue/commit/fb0e4e5b2af9732482ca91d70bf3eedf3994ec83))


### Bug Fixes

* **board:** show machine usage in the terminal cost view ([#2921](https://github.com/avivsinai/agent-message-queue/issues/2921)) ([04a7246](https://github.com/avivsinai/agent-message-queue/commit/04a7246485eca9dc0468484c9058570cc6edd6fa))
* **board:** start with an old saved snapshot ([#2925](https://github.com/avivsinai/agent-message-queue/issues/2925)) ([778ba76](https://github.com/avivsinai/agent-message-queue/commit/778ba7681dc97681c43739d1e57734462539f883))
* **coop:** ignore local PID for foreign wake locks ([#2929](https://github.com/avivsinai/agent-message-queue/issues/2929)) ([febf50c](https://github.com/avivsinai/agent-message-queue/commit/febf50c1ae55869c2b5b081af33ca4659ae86b6e))
* **dispatch:** explain why a seat cannot take its own item ([#2910](https://github.com/avivsinai/agent-message-queue/issues/2910)) ([e08a35c](https://github.com/avivsinai/agent-message-queue/commit/e08a35c7bf95c59f7f30ce42c7e29f43d0c02acb))
* **keepalive:** restore settings after hook uninstall ([#2914](https://github.com/avivsinai/agent-message-queue/issues/2914)) ([a777e17](https://github.com/avivsinai/agent-message-queue/commit/a777e17782834a1ebe3b2a5de50c07c881e2b1ed))
* **zap:** do not refuse a move because of an ended process ([#2919](https://github.com/avivsinai/agent-message-queue/issues/2919)) ([5b78c5a](https://github.com/avivsinai/agent-message-queue/commit/5b78c5afdeccaf27b16d684fcd800090ef67861d))
* **zap:** let a moved project move again and name a refusal's cause ([#2920](https://github.com/avivsinai/agent-message-queue/issues/2920)) ([c142da4](https://github.com/avivsinai/agent-message-queue/commit/c142da45b1da46e9d2c2fe400c50102f3b00f661))
* **zap:** move a project after its seats close ([#2927](https://github.com/avivsinai/agent-message-queue/issues/2927)) ([7b7c933](https://github.com/avivsinai/agent-message-queue/commit/7b7c933d6bb9ba4783f4860785f4f0562edae1b2))
* **zap:** start a move while a seat waits for mail ([#2915](https://github.com/avivsinai/agent-message-queue/issues/2915)) ([8b00750](https://github.com/avivsinai/agent-message-queue/commit/8b0075035ccff64fb7ab8707c163f4e29fcd090d))

## [0.295.0](https://github.com/avivsinai/agent-message-queue/compare/v0.294.0...v0.295.0) (2026-12-23)


### Bug Fixes

* **launch:** admit registered seats to their launch lease ([#2907](https://github.com/avivsinai/agent-message-queue/issues/2907)) ([0d1030a](https://github.com/avivsinai/agent-message-queue/commit/0d1030a1b6425d7b86bf171eeabf761e50768f46))
* **pi:** stop rereading retained requests ([#2908](https://github.com/avivsinai/agent-message-queue/issues/2908)) ([6149000](https://github.com/avivsinai/agent-message-queue/commit/6149000dd4beffb9fd9d517abf293fb2fb1fa62d))
* **zap:** keep tracked project configuration ([#2911](https://github.com/avivsinai/agent-message-queue/issues/2911)) ([27ddfa8](https://github.com/avivsinai/agent-message-queue/commit/27ddfa87268650c9c6cc1993192470bce8c85dff))

## [0.294.0](https://github.com/avivsinai/agent-message-queue/compare/v0.293.0...v0.294.0) (2026-12-23)


### Bug Fixes

* **board:** release memory during busy watch passes ([#2902](https://github.com/avivsinai/agent-message-queue/issues/2902)) ([273e063](https://github.com/avivsinai/agent-message-queue/commit/273e06328e8260165792e70a88708556c07315b8))
* **launch:** read an exec replacement as a live holder ([#2901](https://github.com/avivsinai/agent-message-queue/issues/2901)) ([f972801](https://github.com/avivsinai/agent-message-queue/commit/f9728019336759d0575d3752385f97a4eedd961f))
* **zap:** let a move pass after all seats close ([#2899](https://github.com/avivsinai/agent-message-queue/issues/2899)) ([5766f11](https://github.com/avivsinai/agent-message-queue/commit/5766f1160897cb0a8ff7166602c74d7ac5e9560b))

## [0.293.0](https://github.com/avivsinai/agent-message-queue/compare/v0.292.0...v0.293.0) (2026-12-23)


### Features

* **board:** change a seat's model by replacing it once ([#2818](https://github.com/avivsinai/agent-message-queue/issues/2818)) ([e866ec7](https://github.com/avivsinai/agent-message-queue/commit/e866ec796509b59790142b99fcdf87e7723e9178))
* **board:** let one New team folder offer several providers ([#2890](https://github.com/avivsinai/agent-message-queue/issues/2890)) ([8f950b0](https://github.com/avivsinai/agent-message-queue/commit/8f950b0ecd3b05c84afd887a04d5e793544bf64d))
* **board:** send the daily digest to the published coordinator ([#2869](https://github.com/avivsinai/agent-message-queue/issues/2869)) ([41c0c95](https://github.com/avivsinai/agent-message-queue/commit/41c0c954b9c01d69c82de404174fd759492a74d6))
* **launch:** link the owner phone when a seat starts or resumes ([#2884](https://github.com/avivsinai/agent-message-queue/issues/2884)) ([abb5906](https://github.com/avivsinai/agent-message-queue/commit/abb590695223f22bb7ce02e5be9c9666112ee305))


### Bug Fixes

* **board:** keep the daily digest single and routable ([#2894](https://github.com/avivsinai/agent-message-queue/issues/2894)) ([d27a080](https://github.com/avivsinai/agent-message-queue/commit/d27a08024892e85a26d65cd2915c31e6b26e63ba))
* **board:** map retired page IDs without a warning and migrate them once ([#2889](https://github.com/avivsinai/agent-message-queue/issues/2889)) ([551a523](https://github.com/avivsinai/agent-message-queue/commit/551a5237f50af5e27fe8d5a342fc0187c5744fd3))
* **board:** polish team controls and details ([#2880](https://github.com/avivsinai/agent-message-queue/issues/2880)) ([481c767](https://github.com/avivsinai/agent-message-queue/commit/481c7672233ac8d94f9a2a6356ab2c09179f1c53))
* **board:** preserve same-folder provider choices ([#2898](https://github.com/avivsinai/agent-message-queue/issues/2898)) ([7006be4](https://github.com/avivsinai/agent-message-queue/commit/7006be4892d1f44f4e73e564b1a6519d768ec965))
* **cli:** correct seat and owner-question hints ([#2893](https://github.com/avivsinai/agent-message-queue/issues/2893)) ([cd54d78](https://github.com/avivsinai/agent-message-queue/commit/cd54d780031e211ef27af5fd9d85d81f70fe4e80))
* **cli:** show base compatibility mailboxes as mailbox only in who ([#2888](https://github.com/avivsinai/agent-message-queue/issues/2888)) ([31b414e](https://github.com/avivsinai/agent-message-queue/commit/31b414e8b3789ea55a77c52ef12f1672b0608aa4))
* **cli:** warn when a question to user has no decision options ([#2887](https://github.com/avivsinai/agent-message-queue/issues/2887)) ([c4570bc](https://github.com/avivsinai/agent-message-queue/commit/c4570bc9b66c665c0983ec5bc53619346e658da5))
* **launch:** check every seat process before remove or replace ([#2896](https://github.com/avivsinai/agent-message-queue/issues/2896)) ([d7b77a5](https://github.com/avivsinai/agent-message-queue/commit/d7b77a59066cf9b7b1cf72406b799fd7dbefe747))
* **launch:** confirm embedded Codex seat replacement ([#2881](https://github.com/avivsinai/agent-message-queue/issues/2881)) ([af97d5a](https://github.com/avivsinai/agent-message-queue/commit/af97d5a0f62db387958f1ac579ed13c1d4398b71))
* **usage:** keep history totals while transcripts are read again ([#2891](https://github.com/avivsinai/agent-message-queue/issues/2891)) ([a1435ec](https://github.com/avivsinai/agent-message-queue/commit/a1435ec3893384e628a6b1dd31f5a2256df7d853))
* **usage:** retain history through boundary rewrites ([#2895](https://github.com/avivsinai/agent-message-queue/issues/2895)) ([759b0eb](https://github.com/avivsinai/agent-message-queue/commit/759b0eb8ce17fb9019b516ff3dee1f1d90adab03))
* **zap:** remove private copies after completed moves ([#2897](https://github.com/avivsinai/agent-message-queue/issues/2897)) ([32daef7](https://github.com/avivsinai/agent-message-queue/commit/32daef74d08baca7572d6c58a6627db4baa9d8b8))
* **zaptx:** remove received copy on abort ([#2892](https://github.com/avivsinai/agent-message-queue/issues/2892)) ([e5e345e](https://github.com/avivsinai/agent-message-queue/commit/e5e345ebdedbb00ad8b7538d5d1a7a794d83c789))


### Performance Improvements

* **board:** reuse request identity lookups ([#2878](https://github.com/avivsinai/agent-message-queue/issues/2878)) ([0d18b35](https://github.com/avivsinai/agent-message-queue/commit/0d18b35da7de7ddedb93ba0f07bcb5032347a0cf))

## [0.292.0](https://github.com/avivsinai/agent-message-queue/compare/v0.291.0...v0.292.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **dispatch:** remove require_different_review_model and review-models query ([#2876](https://github.com/avivsinai/agent-message-queue/issues/2876))

### Features

* **dispatch:** remove require_different_review_model and review-models query ([#2876](https://github.com/avivsinai/agent-message-queue/issues/2876)) ([f4ef44e](https://github.com/avivsinai/agent-message-queue/commit/f4ef44e65fc31400d264f764ffe328d22e7b5128))


### Bug Fixes

* **wake:** report busy and displaced pi bridges precisely ([#2879](https://github.com/avivsinai/agent-message-queue/issues/2879)) ([433717f](https://github.com/avivsinai/agent-message-queue/commit/433717ff07f1297cf14fdde364ba6dfebe87fa04))

## [0.291.0](https://github.com/avivsinai/agent-message-queue/compare/v0.290.0...v0.291.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **cli:** remove session resume (use launch --resume-only)
* **cli:** remove peer pair (use amq-bridge peer add or pair)
* **cli:** remove watch (monitor --peek; JSON, limit 20, exit 5)
* **cli:** remove dead --managed-symphony-* flags
* **acp:** remove unused AMQ_ACP_REMOTE env check
* **board:** remove extensions/projects reader and views

### refactor

* **acp:** remove unused AMQ_ACP_REMOTE env check ([1237703](https://github.com/avivsinai/agent-message-queue/commit/123770303e2bc04b2424909407b3463060192650))
* **board:** remove extensions/projects reader and views ([1237703](https://github.com/avivsinai/agent-message-queue/commit/123770303e2bc04b2424909407b3463060192650))
* **cli:** remove dead --managed-symphony-* flags ([1237703](https://github.com/avivsinai/agent-message-queue/commit/123770303e2bc04b2424909407b3463060192650))
* **cli:** remove peer pair (use amq-bridge peer add or pair) ([1511aad](https://github.com/avivsinai/agent-message-queue/commit/1511aadbe6ca8ef2aae6a86f13436ffcb466a006))
* **cli:** remove session resume (use launch --resume-only) ([1511aad](https://github.com/avivsinai/agent-message-queue/commit/1511aadbe6ca8ef2aae6a86f13436ffcb466a006))
* **cli:** remove watch (monitor --peek; JSON, limit 20, exit 5) ([1511aad](https://github.com/avivsinai/agent-message-queue/commit/1511aadbe6ca8ef2aae6a86f13436ffcb466a006))


### Features

* **coop:** report Codex seat status ([#2815](https://github.com/avivsinai/agent-message-queue/issues/2815)) ([7a6622b](https://github.com/avivsinai/agent-message-queue/commit/7a6622b43bf45a318acd2f63b9680550ac68b568))
* **instruction:** import standing orders as owner decisions ([#2817](https://github.com/avivsinai/agent-message-queue/issues/2817)) ([c1c4581](https://github.com/avivsinai/agent-message-queue/commit/c1c4581ae81af6ad6ab21a7a79b1f67c418ef9da))
* **keepalive:** add uninstall-hook to remove the SessionStart registration ([#2867](https://github.com/avivsinai/agent-message-queue/issues/2867)) ([7ca1f9c](https://github.com/avivsinai/agent-message-queue/commit/7ca1f9c11ca8702304eaa1d4b0f5dbfb708e171a))


### Bug Fixes

* **agyidentity:** bound diagnostic drain and preserve acquisition errors ([#2829](https://github.com/avivsinai/agent-message-queue/issues/2829)) ([14dc79d](https://github.com/avivsinai/agent-message-queue/commit/14dc79da235f8fb2b085d6fe56f60c61796e43a1))
* **board:** let an idle page take automatic updates ([#2846](https://github.com/avivsinai/agent-message-queue/issues/2846)) ([e583242](https://github.com/avivsinai/agent-message-queue/commit/e583242395a8bcff2a20613184af8729ada9b05f))
* **cli:** name a Codex session after the npm launcher execs its native binary ([#2842](https://github.com/avivsinai/agent-message-queue/issues/2842)) ([fcee7d1](https://github.com/avivsinai/agent-message-queue/commit/fcee7d15c5e0c771e07fa45b65005f9266f13b28))
* **collect:** resume history after clock rollback ([#2849](https://github.com/avivsinai/agent-message-queue/issues/2849)) ([9749813](https://github.com/avivsinai/agent-message-queue/commit/9749813f32a564a9cc2849b2ffb55b3371281d90))
* **coop:** preserve seat-status hooks when Claude probing fails ([#2858](https://github.com/avivsinai/agent-message-queue/issues/2858)) ([fe46477](https://github.com/avivsinai/agent-message-queue/commit/fe464777921050591a97a34b68ef860703576756))
* **harness:** tolerate transient macOS process-group cleanup refusal ([#2853](https://github.com/avivsinai/agent-message-queue/issues/2853)) ([8ec368d](https://github.com/avivsinai/agent-message-queue/commit/8ec368d6f901cbe5ae27fccd5d64a76533b35a84))
* **launch:** say why a seat from another container cannot be checked ([#2875](https://github.com/avivsinai/agent-message-queue/issues/2875)) ([dc82b65](https://github.com/avivsinai/agent-message-queue/commit/dc82b65b745cc6cfe66bb8766b16b2099b642f1d))
* **launch:** stop a live Pi seat instead of reporting it as exited ([#2859](https://github.com/avivsinai/agent-message-queue/issues/2859)) ([75aa301](https://github.com/avivsinai/agent-message-queue/commit/75aa3017d3917aeece4503954186246f08368c52))
* **remote:** keep a replacement endpoint's socket when the old one stops ([#2861](https://github.com/avivsinai/agent-message-queue/issues/2861)) ([ac03b70](https://github.com/avivsinai/agent-message-queue/commit/ac03b709a3ac28fe800a1a01f32ac018f55c649d))
* **remote:** order sweep and compaction by parsed write time ([#2870](https://github.com/avivsinai/agent-message-queue/issues/2870)) ([0c49f6d](https://github.com/avivsinai/agent-message-queue/commit/0c49f6dcbb2e3b1906a96a5342731a8053180838))
* **usage:** count nested workflow subagent transcripts ([#2863](https://github.com/avivsinai/agent-message-queue/issues/2863)) ([f75a013](https://github.com/avivsinai/agent-message-queue/commit/f75a0130b89552454da1572b212b16e2668786cc))
* **wake:** refuse failed dialog hook version probes ([#2864](https://github.com/avivsinai/agent-message-queue/issues/2864)) ([7bf2b59](https://github.com/avivsinai/agent-message-queue/commit/7bf2b590e1dfb6d1be53bb16f41c843d27d8cb0f))


### Performance Improvements

* **board:** reduce idle board memory ([#2871](https://github.com/avivsinai/agent-message-queue/issues/2871)) ([17ce654](https://github.com/avivsinai/agent-message-queue/commit/17ce6547892a3bf4afdbcdfababe1b401ae21b4c))

## [0.290.0](https://github.com/avivsinai/agent-message-queue/compare/v0.289.0...v0.290.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **cli:** remove amq zap and doctor --migrate-home ([#2833](https://github.com/avivsinai/agent-message-queue/issues/2833))

### refactor

* **cli:** remove amq zap and doctor --migrate-home ([#2833](https://github.com/avivsinai/agent-message-queue/issues/2833)) ([c09c922](https://github.com/avivsinai/agent-message-queue/commit/c09c922379f9417f625c3690ec3b20ce05560343))


### Bug Fixes

* **board:** reflow every view at narrow widths and restore shared control styles ([#2837](https://github.com/avivsinai/agent-message-queue/issues/2837)) ([b3045ae](https://github.com/avivsinai/agent-message-queue/commit/b3045ae12faaa7d1f8fe53fc24f881b5ea03569f))
* **board:** stack Teams detail panel and style buttons with shared classes ([#2834](https://github.com/avivsinai/agent-message-queue/issues/2834)) ([b17466d](https://github.com/avivsinai/agent-message-queue/commit/b17466d8c6ef60d670f4c6fef9115f234774c36e))
* **keepalive:** omit --permission-mode flag in claude-print and align docs ([#2822](https://github.com/avivsinai/agent-message-queue/issues/2822)) ([f4705e8](https://github.com/avivsinai/agent-message-queue/commit/f4705e84c865551f381649d2e59ed4e6bc432556))


### Performance Improvements

* **board:** return freed memory to the system after an idle floor pass ([#2838](https://github.com/avivsinai/agent-message-queue/issues/2838)) ([f6f45e3](https://github.com/avivsinai/agent-message-queue/commit/f6f45e331ac74144db77531b389defc180c784ed))

## [0.289.0](https://github.com/avivsinai/agent-message-queue/compare/v0.288.0...v0.289.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **board:** pick type, provider and model for each seat in New team ([#2816](https://github.com/avivsinai/agent-message-queue/issues/2816))

### Features

* **board:** expose per-seat 5m and 1h cache-write split across usage views ([#2823](https://github.com/avivsinai/agent-message-queue/issues/2823)) ([0fa4071](https://github.com/avivsinai/agent-message-queue/commit/0fa4071ef7eb187a558f94ff5899bcd1015b32bd))
* **board:** pick type, provider and model for each seat in New team ([#2816](https://github.com/avivsinai/agent-message-queue/issues/2816)) ([1fd09df](https://github.com/avivsinai/agent-message-queue/commit/1fd09df06bd005b7e24a41ca355c4914a85fca8f))
* **board:** run the scheduled Retro weekly on Sunday ([#2806](https://github.com/avivsinai/agent-message-queue/issues/2806)) ([e564cef](https://github.com/avivsinai/agent-message-queue/commit/e564cef0069adc6b76701375be5fb049dc5e0a23))


### Bug Fixes

* **board:** keep every view inside the desktop shell ([#2831](https://github.com/avivsinai/agent-message-queue/issues/2831)) ([2016b3d](https://github.com/avivsinai/agent-message-queue/commit/2016b3d8e7694fce8a00b07e038ac3a07feb93bb))
* **board:** keep history view schema 1 and preserve journal pass on read failure ([#2832](https://github.com/avivsinai/agent-message-queue/issues/2832)) ([ed81eeb](https://github.com/avivsinai/agent-message-queue/commit/ed81eeb14f6258189743c0417ebcefcce69ac59e))
* **board:** stop rewriting unchanged history views ([#2828](https://github.com/avivsinai/agent-message-queue/issues/2828)) ([a42a6c2](https://github.com/avivsinai/agent-message-queue/commit/a42a6c21e9783185ee2f136ae814c11af52fcc81))
* **launch:** restore recovery after a provider exec failure ([#2796](https://github.com/avivsinai/agent-message-queue/issues/2796)) ([e110205](https://github.com/avivsinai/agent-message-queue/commit/e110205946e381ca0a81e281904d231b593fc099))

## [0.288.0](https://github.com/avivsinai/agent-message-queue/compare/v0.287.0...v0.288.0) (2026-12-21)


### Features

* **board:** redesign the board as one shell with Inbox, Teams, Work, Rules, Health and Usage ([#2767](https://github.com/avivsinai/agent-message-queue/issues/2767)) ([473451c](https://github.com/avivsinai/agent-message-queue/commit/473451cdf169405bc27dc57a284b5068bfff7348))
* **instruction:** propose promise closes from Delivers commit trailers ([#2794](https://github.com/avivsinai/agent-message-queue/issues/2794)) ([b6e878e](https://github.com/avivsinai/agent-message-queue/commit/b6e878ee8a91dd0cbf794b3ebf98af73c2f91efc))
* **launch:** add one seat to a running team with amq launch seat add ([#2770](https://github.com/avivsinai/agent-message-queue/issues/2770)) ([9dec5e5](https://github.com/avivsinai/agent-message-queue/commit/9dec5e57ab2dfc940e58c4cfa2e75e6ec9833ce6))
* **launch:** adopt an existing agy conversation with file and process proof ([#2702](https://github.com/avivsinai/agent-message-queue/issues/2702)) ([6c761f0](https://github.com/avivsinai/agent-message-queue/commit/6c761f0413e6f59fd61357033bd16b09b083529c))
* **team:** declare consultant seats with amq team new --consultant ([#2793](https://github.com/avivsinai/agent-message-queue/issues/2793)) ([f34d976](https://github.com/avivsinai/agent-message-queue/commit/f34d976e81bd9a0be96c2fc1376afac2ac71423c))


### Bug Fixes

* **board:** authenticate retained history record identity ([#2800](https://github.com/avivsinai/agent-message-queue/issues/2800)) ([f89f150](https://github.com/avivsinai/agent-message-queue/commit/f89f1506f858d7e11a248308b3e779fef5549c16))
* **board:** batch evidence directory syncs ([#2803](https://github.com/avivsinai/agent-message-queue/issues/2803)) ([9fa3e4a](https://github.com/avivsinai/agent-message-queue/commit/9fa3e4add38a6c3bbb43716108739f54708c5460))
* **board:** do not cache a failed request index ([#2788](https://github.com/avivsinai/agent-message-queue/issues/2788)) ([ae6be09](https://github.com/avivsinai/agent-message-queue/commit/ae6be09de18c39e8c498c2cd077ee432f6bdceb2))
* **board:** hide signed Allow once when the board cannot sign ([#2792](https://github.com/avivsinai/agent-message-queue/issues/2792)) ([6d6d0c9](https://github.com/avivsinai/agent-message-queue/commit/6d6d0c92e416755fa5c8e551619006d6c4dd3f10))
* **board:** read the user config once when the project path is the same file ([#2810](https://github.com/avivsinai/agent-message-queue/issues/2810)) ([9fbdd1d](https://github.com/avivsinai/agent-message-queue/commit/9fbdd1d7404ee3602751027fe319e7c58b41b624))
* **board:** require the trust check to resume a saved team Start ([#2787](https://github.com/avivsinai/agent-message-queue/issues/2787)) ([44726f8](https://github.com/avivsinai/agent-message-queue/commit/44726f8c856a1e67991689337508e9c749e9002e))
* **board:** retry missing floor evidence ([#2781](https://github.com/avivsinai/agent-message-queue/issues/2781)) ([9af5b66](https://github.com/avivsinai/agent-message-queue/commit/9af5b667e49bf69ac4f6f45948c4e10b4c5405d1))
* **board:** reuse floor request evidence across quiet ticks ([#2780](https://github.com/avivsinai/agent-message-queue/issues/2780)) ([d72c1a7](https://github.com/avivsinai/agent-message-queue/commit/d72c1a7cadf37310950387900f389676783e0149))
* **board:** share the New team name rule ([#2802](https://github.com/avivsinai/agent-message-queue/issues/2802)) ([c824ee2](https://github.com/avivsinai/agent-message-queue/commit/c824ee28ad1389c03b30058398f4df823f4dc91c))
* **cli:** name owner capture setup in configure guidance ([#2809](https://github.com/avivsinai/agent-message-queue/issues/2809)) ([a67caed](https://github.com/avivsinai/agent-message-queue/commit/a67caed8ce9fe9d575127281e9b264909ae32880))
* **coop:** Codex seats ring at once when the version cache rules out the update prompt ([#2785](https://github.com/avivsinai/agent-message-queue/issues/2785)) ([9d7d8dc](https://github.com/avivsinai/agent-message-queue/commit/9d7d8dc92e005e4695c14f362cde6d115300ebea))
* **fsq:** batch macOS state durability barriers ([#2812](https://github.com/avivsinai/agent-message-queue/issues/2812)) ([4e95383](https://github.com/avivsinai/agent-message-queue/commit/4e95383e8cbebcbf15e18f7c0d4589606534b2f7))
* **launch:** disclose granted provider authority ([#2759](https://github.com/avivsinai/agent-message-queue/issues/2759)) ([9b7335a](https://github.com/avivsinai/agent-message-queue/commit/9b7335a0e7e430c7cdefcc82a8ceacf214432dca))
* **launch:** name amq launch resume --all in the reboot remedy ([#2795](https://github.com/avivsinai/agent-message-queue/issues/2795)) ([4e83567](https://github.com/avivsinai/agent-message-queue/commit/4e83567493b36ee06a7d516ffebd29e94aee9917))
* **launch:** rebind refusals name the real cause and apply only to close ([#2786](https://github.com/avivsinai/agent-message-queue/issues/2786)) ([7287da6](https://github.com/avivsinai/agent-message-queue/commit/7287da6032c81697d5459a1f982095fb89c676d8))
* **launch:** recognize live tasks during Linux exec ([#2808](https://github.com/avivsinai/agent-message-queue/issues/2808)) ([83b768a](https://github.com/avivsinai/agent-message-queue/commit/83b768a7048a05cf39f5b445c1fe94a7ca406558))
* **launch:** settle acknowledged agy exec failures like mint ([#2784](https://github.com/avivsinai/agent-message-queue/issues/2784)) ([cd0eb39](https://github.com/avivsinai/agent-message-queue/commit/cd0eb3934ae8412284872173c3eddf0eccea987a))
* **launch:** settle provider execution outcomes safely ([#2782](https://github.com/avivsinai/agent-message-queue/issues/2782)) ([92aa463](https://github.com/avivsinai/agent-message-queue/commit/92aa463d6fc57356282bb5c422a7fcc7efedcf3c))
* **pi:** keep the bridge off pi's main thread for activity, heartbeats and the start token ([#2789](https://github.com/avivsinai/agent-message-queue/issues/2789)) ([958e9a3](https://github.com/avivsinai/agent-message-queue/commit/958e9a326a88a157882fd5203f715b3a9065e67f))
* **team:** derive a valid default team name and refuse ignored flags ([#2791](https://github.com/avivsinai/agent-message-queue/issues/2791)) ([7e1d88e](https://github.com/avivsinai/agent-message-queue/commit/7e1d88e45bf6012c96d60d7193180a0aabd8c96e))
* **team:** reject reserved session directory name ([#2798](https://github.com/avivsinai/agent-message-queue/issues/2798)) ([c9da033](https://github.com/avivsinai/agent-message-queue/commit/c9da033c2a0a1982945bd8dafe5ddab5a9a8bd9f))
* **usage:** retry the macOS permission error while an exited command's process group empties ([#2814](https://github.com/avivsinai/agent-message-queue/issues/2814)) ([43ac42a](https://github.com/avivsinai/agent-message-queue/commit/43ac42a76f7eee8756974abdcb9cb5b634bd2cfa))
* **wake:** ignore exited Codex rollout holders ([#2804](https://github.com/avivsinai/agent-message-queue/issues/2804)) ([83e9617](https://github.com/avivsinai/agent-message-queue/commit/83e96174cdc26c1e04dcf97e91d7f23310f1c411))
* **wake:** preserve provider identity and bound Startup holds ([3214da8](https://github.com/avivsinai/agent-message-queue/commit/3214da86d4fe4910b86b0fbbf3fb1a55fb48a73e))

## [0.287.0](https://github.com/avivsinai/agent-message-queue/compare/v0.286.0...v0.287.0) (2026-12-19)


### Features

* **board:** passkey sign-off for confirmed New team Start ([#2777](https://github.com/avivsinai/agent-message-queue/issues/2777)) ([c128343](https://github.com/avivsinai/agent-message-queue/commit/c1283434a0956226754c3842752b980aac1211e9))
* **board:** show live coop exec teams on the Teams page ([#2766](https://github.com/avivsinai/agent-message-queue/issues/2766)) ([5600b5a](https://github.com/avivsinai/agent-message-queue/commit/5600b5abead591c9c81f4a50e3af0aded05391df))


### Bug Fixes

* **launch:** preserve the layout when a rebind launcher would close ([#2773](https://github.com/avivsinai/agent-message-queue/issues/2773)) ([3c0b801](https://github.com/avivsinai/agent-message-queue/commit/3c0b80137e0a662e416c36ea3c7e55fabe511c33))
* **loginservice:** show AMQ for macOS login items ([#2760](https://github.com/avivsinai/agent-message-queue/issues/2760)) ([78a8d75](https://github.com/avivsinai/agent-message-queue/commit/78a8d755806d44cc9927b72c171078785aaa0bb3))
* **usage:** arm incremental history merges for repeated row hashes ([#2775](https://github.com/avivsinai/agent-message-queue/issues/2775)) ([519f81c](https://github.com/avivsinai/agent-message-queue/commit/519f81c389f32810780538775163fb718f7c6478))

## [0.286.0](https://github.com/avivsinai/agent-message-queue/compare/v0.285.0...v0.286.0) (2026-12-19)


### Features

* **board:** confirmed Preview and Start for schema-2 New team (server side) ([#2772](https://github.com/avivsinai/agent-message-queue/issues/2772)) ([32dae76](https://github.com/avivsinai/agent-message-queue/commit/32dae767791a2588f864c7bcd0c0a67f44d1bdf8))
* **board:** sign terminal dialog approvals with passkeys ([15367f7](https://github.com/avivsinai/agent-message-queue/commit/15367f71ce88448fcb6fd857521acc631f35477b))
* **launch:** preview seat authority in plain words ([#2756](https://github.com/avivsinai/agent-message-queue/issues/2756)) ([6bb8f08](https://github.com/avivsinai/agent-message-queue/commit/6bb8f0805f5d0badc53c300c5b3cb71da7386891))
* **permissions:** enable board passkey auto-allow writes ([5f7fa6d](https://github.com/avivsinai/agent-message-queue/commit/5f7fa6db0d8a53975d0ab3b7f1190a7d5712ca4a))
* **team:** create a team with one command and one Enter ([#2748](https://github.com/avivsinai/agent-message-queue/issues/2748)) ([7420e49](https://github.com/avivsinai/agent-message-queue/commit/7420e496ad31274d60803df7577bff027e35ffdd))
* **team:** read consultant seat declarations ([#2764](https://github.com/avivsinai/agent-message-queue/issues/2764)) ([3fa34e4](https://github.com/avivsinai/agent-message-queue/commit/3fa34e4b218502df7427f08ea585a9d82ed2be44))


### Bug Fixes

* **board:** check PTY close errors in confirmation test ([#2762](https://github.com/avivsinai/agent-message-queue/issues/2762)) ([3738592](https://github.com/avivsinai/agent-message-queue/commit/37385921eef4c119d6a958a6f129f91c19da3abe))
* **board:** refuse a passkey route to a folder that is not a session ([#2768](https://github.com/avivsinai/agent-message-queue/issues/2768)) ([9144d97](https://github.com/avivsinai/agent-message-queue/commit/9144d9797a6be12304725dabaa94caa35fc9eed2))
* **launch:** check the declared target before a rebind closes the layout ([#2752](https://github.com/avivsinai/agent-message-queue/issues/2752)) ([2a9633d](https://github.com/avivsinai/agent-message-queue/commit/2a9633d1243ac144adac2dc89baa586fedc2290b))
* **launch:** confirm provider execution before success ([#2754](https://github.com/avivsinai/agent-message-queue/issues/2754)) ([ca64da7](https://github.com/avivsinai/agent-message-queue/commit/ca64da7f9ce53c60be0602c6110b3394af42fc2c))
* **wake:** follow Homebrew upgrades for managed seat wakes ([#2765](https://github.com/avivsinai/agent-message-queue/issues/2765)) ([ab0159e](https://github.com/avivsinai/agent-message-queue/commit/ab0159e56e6ac578e522399c5f743f00353bc1b1))

## [0.285.0](https://github.com/avivsinai/agent-message-queue/compare/v0.284.0...v0.285.0) (2026-12-19)


### Features

* **instruction:** backfill display aliases for existing owner records ([#2747](https://github.com/avivsinai/agent-message-queue/issues/2747)) ([a6a4e85](https://github.com/avivsinai/agent-message-queue/commit/a6a4e85e1e553de79056a81e986a9b34b4bb91e9))
* **launch:** add opt-in Claude seat status ([04aad1f](https://github.com/avivsinai/agent-message-queue/commit/04aad1f4904cad7a67de2c8f0837ea03b9e828a5))
* **launch:** let .amq/launch.json choose the placement target ([#2741](https://github.com/avivsinai/agent-message-queue/issues/2741)) ([ee180f8](https://github.com/avivsinai/agent-message-queue/commit/ee180f823e04c143eaea9e9a148cdf49c066cf84))


### Bug Fixes

* **coop:** reinstall co-op hooks and trust them again after this upgrade ([04aad1f](https://github.com/avivsinai/agent-message-queue/commit/04aad1f4904cad7a67de2c8f0837ea03b9e828a5))
* **workspace:** give each diagnostic git spawn its own budget and type context kills as timeouts ([#2749](https://github.com/avivsinai/agent-message-queue/issues/2749)) ([52724b4](https://github.com/avivsinai/agent-message-queue/commit/52724b4dfee115d0428eab780d65163369b6324f))


### Performance Improvements

* **board:** splice incremental history views ([#2750](https://github.com/avivsinai/agent-message-queue/issues/2750)) ([3915323](https://github.com/avivsinai/agent-message-queue/commit/39153232da57ccd7c7b717152bfa03a35abaea23))

## [0.284.0](https://github.com/avivsinai/agent-message-queue/compare/v0.283.0...v0.284.0) (2026-12-18)


### Features

* **board:** open a detail panel from the Teams canvas ([#2730](https://github.com/avivsinai/agent-message-queue/issues/2730)) ([cd8ba21](https://github.com/avivsinai/agent-message-queue/commit/cd8ba211418e78e7252aab29648101f9edf9136e)), closes [#2682](https://github.com/avivsinai/agent-message-queue/issues/2682)
* **instruction:** write stable display aliases and import owner history ([#2725](https://github.com/avivsinai/agent-message-queue/issues/2725)) ([78dced3](https://github.com/avivsinai/agent-message-queue/commit/78dced38a317a58647ca2b5b4c251eaa700c210f))
* **launch:** join declared seats to a running Ghostty layout ([#2642](https://github.com/avivsinai/agent-message-queue/issues/2642)) ([187cdb4](https://github.com/avivsinai/agent-message-queue/commit/187cdb405bded134a4eb1082d63162ebfde83159))
* **permissions:** phone writes, Undo and forget; restart machine agent ([29e7edb](https://github.com/avivsinai/agent-message-queue/commit/29e7edb9dc9e4115a144f8aebf048f514215532d))


### Bug Fixes

* **launch:** correct the Ghostty placement remedy ([#2742](https://github.com/avivsinai/agent-message-queue/issues/2742)) ([12c8942](https://github.com/avivsinai/agent-message-queue/commit/12c89428d344febedc0c2d9734b0fd1f631dbdd5))
* **wake:** stop re-asking the pi bridge after repeated failed doorbell turns ([#2734](https://github.com/avivsinai/agent-message-queue/issues/2734)) ([875a6ca](https://github.com/avivsinai/agent-message-queue/commit/875a6caee2f5e21078901560b6b12ef557a08062))


### Performance Improvements

* **board:** read history index metadata without a full decode and stream the view ([#2739](https://github.com/avivsinai/agent-message-queue/issues/2739)) ([338ca6d](https://github.com/avivsinai/agent-message-queue/commit/338ca6d677db89953008c54d8a33ff104190071c))

## [0.283.0](https://github.com/avivsinai/agent-message-queue/compare/v0.282.0...v0.283.0) (2026-12-18)


### Features

* **instruction:** read Codex owner-input evidence before its writer ships ([#2726](https://github.com/avivsinai/agent-message-queue/issues/2726)) ([55e8c6a](https://github.com/avivsinai/agent-message-queue/commit/55e8c6a4b2d46390bfd3ee90cb2981df8884954c))


### Bug Fixes

* **board:** clarify permission-learning decisions ([#2727](https://github.com/avivsinai/agent-message-queue/issues/2727)) ([b2e0aff](https://github.com/avivsinai/agent-message-queue/commit/b2e0aff0c10708aa3ba1f021fce80dbdca39479a))
* **instruction:** refuse an imported record as a supersede successor ([#2717](https://github.com/avivsinai/agent-message-queue/issues/2717)) ([956590d](https://github.com/avivsinai/agent-message-queue/commit/956590d3ff700f04c394f945bcd19cdd78e315a9))
* **launch:** report refused close seats as still running ([#2721](https://github.com/avivsinai/agent-message-queue/issues/2721)) ([89c410b](https://github.com/avivsinai/agent-message-queue/commit/89c410b2da9d3e4f54785a4d572bebe6c904ebd1))
* **setup:** accept every provider's committed trust and bypass flags ([#2718](https://github.com/avivsinai/agent-message-queue/issues/2718)) ([14ed0de](https://github.com/avivsinai/agent-message-queue/commit/14ed0de0cf4c5967f17bd3c83aa0e42cca7a608d))
* **setup:** provision an existing session root directly instead of nesting it ([#2719](https://github.com/avivsinai/agent-message-queue/issues/2719)) ([8dd7ba7](https://github.com/avivsinai/agent-message-queue/commit/8dd7ba71cc11fa55b826f0e1d6e945b1784b1fe3))
* **wake:** keep the parked cadence while a draft holds the input ([#2731](https://github.com/avivsinai/agent-message-queue/issues/2731)) ([8dfd9eb](https://github.com/avivsinai/agent-message-queue/commit/8dfd9eba681add393f209470073d5fd13bef7a1b))
* **wake:** use hook stale deadline for reminders ([#2722](https://github.com/avivsinai/agent-message-queue/issues/2722)) ([9869480](https://github.com/avivsinai/agent-message-queue/commit/986948074ab5940749fd505094bd0bb8d907ccb0))

## [0.282.0](https://github.com/avivsinai/agent-message-queue/compare/v0.281.0...v0.282.0) (2026-12-18)


### Features

* **instruction:** read agy owner-input evidence before its writer ships ([#2716](https://github.com/avivsinai/agent-message-queue/issues/2716)) ([3817432](https://github.com/avivsinai/agent-message-queue/commit/38174328b7cb700b22522a712d27ca6da7a55f8e))


### Bug Fixes

* **wake:** give a parked doorbell one full reminder at its first parked offer ([#2714](https://github.com/avivsinai/agent-message-queue/issues/2714)) ([70c0845](https://github.com/avivsinai/agent-message-queue/commit/70c08452ce81f8976812a0130fd94bf837975bc8))


### Performance Improvements

* **board:** reuse unchanged history aggregates ([#2685](https://github.com/avivsinai/agent-message-queue/issues/2685)) ([197ed14](https://github.com/avivsinai/agent-message-queue/commit/197ed14c99b882bbcf422133daa374173e522ce1))

## [0.281.0](https://github.com/avivsinai/agent-message-queue/compare/v0.280.0...v0.281.0) (2026-12-18)


### Features

* **board:** apply newer snapshots automatically while the owner is idle ([#2652](https://github.com/avivsinai/agent-message-queue/issues/2652)) ([a7a0a2b](https://github.com/avivsinai/agent-message-queue/commit/a7a0a2b3910cd254123871dc6827b86991bbfe2c))
* **board:** detect a stale running binary after upgrade and add amq-board service restart ([#2695](https://github.com/avivsinai/agent-message-queue/issues/2695)) ([b17eb02](https://github.com/avivsinai/agent-message-queue/commit/b17eb025699ffb2e38a6c940b9984bd459243c3e))
* **board:** keyboard and pinch zoom on the Team chart ([#2698](https://github.com/avivsinai/agent-message-queue/issues/2698)) ([8c7f327](https://github.com/avivsinai/agent-message-queue/commit/8c7f32786f00c109811bcf7b76492f1f3a9fd33e))
* **board:** one team index inside the Teams page instead of per-team nav links ([#2700](https://github.com/avivsinai/agent-message-queue/issues/2700)) ([82c0680](https://github.com/avivsinai/agent-message-queue/commit/82c0680b14a65fe47198ec4f1e5be1c789568341))
* **board:** pan and zoom the Team chart on desktop ([#2683](https://github.com/avivsinai/agent-message-queue/issues/2683)) ([779ecce](https://github.com/avivsinai/agent-message-queue/commit/779ecceb76d7b0187e1450aacc0558075208eb3a))
* **board:** read schema-2 team create requests with per-seat harness and model (writer stays off) ([#2690](https://github.com/avivsinai/agent-message-queue/issues/2690)) ([d6a1452](https://github.com/avivsinai/agent-message-queue/commit/d6a1452af0dfe4860b19dce83c8c10952bb1a605))
* **board:** truthful prompt notes and role layout on Team chart cards ([#2712](https://github.com/avivsinai/agent-message-queue/issues/2712)) ([4b485f2](https://github.com/avivsinai/agent-message-queue/commit/4b485f238c2d78c0aeb463db40c6f9fd6f7c5553))
* **instruction:** read imported owner history as inert status evidence (dry run only) ([#2703](https://github.com/avivsinai/agent-message-queue/issues/2703)) ([7b6c3a4](https://github.com/avivsinai/agent-message-queue/commit/7b6c3a449018e646e80fe06eb5092129c904dbfe))
* **instruction:** resolve stable display aliases in instruction show and list ([#2680](https://github.com/avivsinai/agent-message-queue/issues/2680)) ([9f219b4](https://github.com/avivsinai/agent-message-queue/commit/9f219b4d3c73127757875c389551d307bf69c2c0))
* **instruction:** turn on owner Accept and Drop writes (readers shipped in v0.277.0) ([#2667](https://github.com/avivsinai/agent-message-queue/issues/2667)) ([2ecb313](https://github.com/avivsinai/agent-message-queue/commit/2ecb313d8de2046f5c6940e4778c8f11f5dd43eb))
* **instruction:** turn on promise writes for instruction assignees (readers shipped in v0.277.0) ([#2669](https://github.com/avivsinai/agent-message-queue/issues/2669)) ([bb1c60c](https://github.com/avivsinai/agent-message-queue/commit/bb1c60c2673acd92a6c83eb2f505751ab556ceb0))
* **launch:** add --on-live keep to open new seats in a running team ([#2665](https://github.com/avivsinai/agent-message-queue/issues/2665)) ([3fead74](https://github.com/avivsinai/agent-message-queue/commit/3fead74ac14cd000d23d3cbcb15d2f51b902baef))
* **launch:** open newly declared seats in a running Rex team ([#2650](https://github.com/avivsinai/agent-message-queue/issues/2650)) ([8f4ce85](https://github.com/avivsinai/agent-message-queue/commit/8f4ce85cd93e2d95146040538097acf985a0ef3a))
* **launch:** open Rex seats beside the launching pane with current_window ([#2651](https://github.com/avivsinai/agent-message-queue/issues/2651)) ([13b78d5](https://github.com/avivsinai/agent-message-queue/commit/13b78d5ae737d9aa0cb96e779661ee60545408e6))
* **launch:** prepare agy participants through launchapi and setup ([#2704](https://github.com/avivsinai/agent-message-queue/issues/2704)) ([4a7891b](https://github.com/avivsinai/agent-message-queue/commit/4a7891b26915a877a196ae5edb53f2d12ce0f5b8))
* **launch:** read startup signal plan slots before their writer ships ([#2713](https://github.com/avivsinai/agent-message-queue/issues/2713)) ([c2b546b](https://github.com/avivsinai/agent-message-queue/commit/c2b546b145e303e05b010734131d3f857ad77c8e))
* **launch:** write recover_exited_seats true for new team declarations ([#2699](https://github.com/avivsinai/agent-message-queue/issues/2699)) ([019ea85](https://github.com/avivsinai/agent-message-queue/commit/019ea85e9cf393cc42ae7bb04cf92f6e0f7c5563))
* **permissions:** 15-second undo and two-step deny for learned permission writes (writers stay off) ([#2670](https://github.com/avivsinai/agent-message-queue/issues/2670)) ([a005036](https://github.com/avivsinai/agent-message-queue/commit/a0050367ab1fbadeb6bd2166b24e2b831c262d3d))
* **presence:** Claude hooks report running and idle seat status ([#2684](https://github.com/avivsinai/agent-message-queue/issues/2684)) ([5e7d8de](https://github.com/avivsinai/agent-message-queue/commit/5e7d8de8aed25d9efe42ff889ff5fb0acfa20adc))


### Bug Fixes

* **adoption:** let Pi adoption ignore a known non-Pi interpreter process ([#2705](https://github.com/avivsinai/agent-message-queue/issues/2705)) ([b39ea60](https://github.com/avivsinai/agent-message-queue/commit/b39ea60764ff0819a0db7a19d1a6fc080bc4b8e7))
* **board:** count Team chart waits with one rule ([#2674](https://github.com/avivsinai/agent-message-queue/issues/2674)) ([d9b3433](https://github.com/avivsinai/agent-message-queue/commit/d9b34334d5a998da2668362103bca05819a40820))
* **board:** let coder removal proceed after the board creates a team ([#2675](https://github.com/avivsinai/agent-message-queue/issues/2675)) ([b595c56](https://github.com/avivsinai/agent-message-queue/commit/b595c56444b5b3d11cd4fac61ad1071412729162))
* **board:** recognize real team-create progress in coder removal ([#2692](https://github.com/avivsinai/agent-message-queue/issues/2692)) ([fddf3fb](https://github.com/avivsinai/agent-message-queue/commit/fddf3fb7f16fca7c360ec7bedfe079cfa9993f01))
* **board:** show teams started with plain amq launch on the Team chart ([#2687](https://github.com/avivsinai/agent-message-queue/issues/2687)) ([e56b85d](https://github.com/avivsinai/agent-message-queue/commit/e56b85da307451f9c26583b845c590fa711a9fa2))
* **board:** stop stale hook activity from looking current on Coders and Team ([#2697](https://github.com/avivsinai/agent-message-queue/issues/2697)) ([16219e1](https://github.com/avivsinai/agent-message-queue/commit/16219e1f938d0eaacf183219ee6a88f43c8efd49))
* **board:** use exact-root Prepare so a new team launches on a fresh project ([#2715](https://github.com/avivsinai/agent-message-queue/issues/2715)) ([8708f0e](https://github.com/avivsinai/agent-message-queue/commit/8708f0e7285b53cb4cf9274f4b279612e586cc71))
* **cli:** warn when team list names a different child session ([#2681](https://github.com/avivsinai/agent-message-queue/issues/2681)) ([7b66324](https://github.com/avivsinai/agent-message-queue/commit/7b6632442a49566baf3f969c41ba0e0db0cbf1a1))
* **doctor:** report managed seats without doorbells ([#2668](https://github.com/avivsinai/agent-message-queue/issues/2668)) ([babc32e](https://github.com/avivsinai/agent-message-queue/commit/babc32e06f225579d3298c8c0298d9bec9821621))
* **instruction:** deliver an undelivered lifecycle action on retry ([#2689](https://github.com/avivsinai/agent-message-queue/issues/2689)) ([f13d718](https://github.com/avivsinai/agent-message-queue/commit/f13d71894c5a1c248b9c5da44b55340ae72e3f63))
* **instruction:** normalize repeated conflict suffixes ([#2661](https://github.com/avivsinai/agent-message-queue/issues/2661)) ([d0db7ef](https://github.com/avivsinai/agent-message-queue/commit/d0db7ef39a7d9961d791a992ba243b20586c9b40))
* **launch:** acknowledge an ordinary agy resume at exec ([#2710](https://github.com/avivsinai/agent-message-queue/issues/2710)) ([a13d2d4](https://github.com/avivsinai/agent-message-queue/commit/a13d2d4c01daa97db9220fe92a88bcea0caf8a24))
* **launch:** give closed first-generation Codex seats on Rex the standard recovery refusal ([#2701](https://github.com/avivsinai/agent-message-queue/issues/2701)) ([6ea4052](https://github.com/avivsinai/agent-message-queue/commit/6ea4052e7c739ab63aeb75e56c5962bc40a7685b))
* **launch:** give terminal title protection its own deadline ([#2696](https://github.com/avivsinai/agent-message-queue/issues/2696)) ([c62c3c9](https://github.com/avivsinai/agent-message-queue/commit/c62c3c9644f9d58ba395a05f6d524d0224c25ba5))
* **launch:** keep a team usable after a seat joins it ([#2664](https://github.com/avivsinai/agent-message-queue/issues/2664)) ([90fc505](https://github.com/avivsinai/agent-message-queue/commit/90fc5057cb2a0ea591aa62412a5c7410f320b6f0))
* **launch:** keep terminal title updates off the launch critical path ([#2678](https://github.com/avivsinai/agent-message-queue/issues/2678)) ([76010ab](https://github.com/avivsinai/agent-message-queue/commit/76010abebc941395cc7f9a719aebbd04d3b3646f))
* **launch:** let a replacement pane wait for its launch ticket ([#2679](https://github.com/avivsinai/agent-message-queue/issues/2679)) ([65cdb22](https://github.com/avivsinai/agent-message-queue/commit/65cdb2213e91484391c608f19e50973d4e266f7a))
* **launch:** refuse unproven-provider recovery before any side effect, and accept agy's bypass flag ([#2688](https://github.com/avivsinai/agent-message-queue/issues/2688)) ([0e8d8d1](https://github.com/avivsinai/agent-message-queue/commit/0e8d8d17d4188b6026b0e7ac472739fca021ae98))
* **launch:** stop two session roots from adopting the same native conversation ([#2711](https://github.com/avivsinai/agent-message-queue/issues/2711)) ([0951c91](https://github.com/avivsinai/agent-message-queue/commit/0951c911e45d3dfbe5630c8bebe2e705a38bd7c4))


### Dependencies

* bump github.com/coder/websocket from 1.8.15 to 1.8.16 ([#2707](https://github.com/avivsinai/agent-message-queue/issues/2707)) ([f953da1](https://github.com/avivsinai/agent-message-queue/commit/f953da1cf56d44c32ea4909ea4f6f879b97a217a))
* bump golang.org/x/crypto from 0.59.0 to 0.61.0 ([#2708](https://github.com/avivsinai/agent-message-queue/issues/2708)) ([1d75b84](https://github.com/avivsinai/agent-message-queue/commit/1d75b8469f3b2ef8f3b3171165d6508d48234eb4))

## [0.280.0](https://github.com/avivsinai/agent-message-queue/compare/v0.279.0...v0.280.0) (2026-12-17)


### Features

* **launch:** name new tmux windows and Ghostty terminals after their seat ([#2663](https://github.com/avivsinai/agent-message-queue/issues/2663)) ([410359f](https://github.com/avivsinai/agent-message-queue/commit/410359fa8d001cb7414a72090bc3a7ab5793e525))
* **launch:** report the Rex tab and pane of each seat ([#2655](https://github.com/avivsinai/agent-message-queue/issues/2655)) ([10516ea](https://github.com/avivsinai/agent-message-queue/commit/10516eac8da07862f0caa595d509b2a94deea1bc))


### Bug Fixes

* **board:** apply reloaded display settings ([#2660](https://github.com/avivsinai/agent-message-queue/issues/2660)) ([c9d6f88](https://github.com/avivsinai/agent-message-queue/commit/c9d6f883bc20c5562ce7bf3061ed777c535b70d7))
* **board:** give compact watch reads the owner-instruction rows so overdue alerts fire ([#2657](https://github.com/avivsinai/agent-message-queue/issues/2657)) ([cb37657](https://github.com/avivsinai/agent-message-queue/commit/cb37657718a7a4ab23af14316ab9ccfa95dd3231))
* **team:** keep matching child root silent ([#2659](https://github.com/avivsinai/agent-message-queue/issues/2659)) ([c8fec8e](https://github.com/avivsinai/agent-message-queue/commit/c8fec8e9997720ec8f42f660680ebfea7c33a582))

## [0.279.0](https://github.com/avivsinai/agent-message-queue/compare/v0.278.1...v0.279.0) (2026-12-17)


### Features

* **board:** user display title, default appearance, and an always-on desktop sidebar ([#2643](https://github.com/avivsinai/agent-message-queue/issues/2643)) ([9d2baa8](https://github.com/avivsinai/agent-message-queue/commit/9d2baa8690058fd20fd9acd89b018009f09e5970))
* **launch:** restore a rebooted fleet and report each seat's readiness ([#2628](https://github.com/avivsinai/agent-message-queue/issues/2628)) ([0af1b6d](https://github.com/avivsinai/agent-message-queue/commit/0af1b6da2face2ea04b21c3e204c3020e8fd17a0))


### Bug Fixes

* **board:** calm one-line notice when run outside a git repository ([#2639](https://github.com/avivsinai/agent-message-queue/issues/2639)) ([99e5cbb](https://github.com/avivsinai/agent-message-queue/commit/99e5cbb1cbe96c9d7477e7a2e1d7dd0d59fcb1fa))
* **team:** warn on ambient base drift ([#2644](https://github.com/avivsinai/agent-message-queue/issues/2644)) ([60e8ea0](https://github.com/avivsinai/agent-message-queue/commit/60e8ea0a09b36fda5c9b7f095b77c8abd98d8ec6))
* **zap:** export retained owner capture conflicts ([#2641](https://github.com/avivsinai/agent-message-queue/issues/2641)) ([6ed7610](https://github.com/avivsinai/agent-message-queue/commit/6ed7610efaed37f7a757c5dbeb3e67446ade9628))

## [0.278.1](https://github.com/avivsinai/agent-message-queue/compare/v0.278.0...v0.278.1) (2026-12-17)


### Bug Fixes

* **board:** fail unrecorded summary on capture conflicts ([#2634](https://github.com/avivsinai/agent-message-queue/issues/2634)) ([5bbe829](https://github.com/avivsinai/agent-message-queue/commit/5bbe8296ce6f686a01282588b18a8de7ba1dbc22))
* **board:** preserve malformed context in watch history ([#2635](https://github.com/avivsinai/agent-message-queue/issues/2635)) ([002ed82](https://github.com/avivsinai/agent-message-queue/commit/002ed8223a7a9e2ea85dc621bb5bb5a034773835))
* **cli:** honor explicit reply kind for pictures ([#2636](https://github.com/avivsinai/agent-message-queue/issues/2636)) ([031826d](https://github.com/avivsinai/agent-message-queue/commit/031826d826b751275e9efdefcdcf66f216671ff2))

## [0.278.0](https://github.com/avivsinai/agent-message-queue/compare/v0.277.0...v0.278.0) (2026-12-17)


### Features

* **permlearn:** accept board channel for block decisions ([#2629](https://github.com/avivsinai/agent-message-queue/issues/2629)) ([79952d1](https://github.com/avivsinai/agent-message-queue/commit/79952d14e2dfe10580bd0cc87ef6507e65a9bce7))


### Bug Fixes

* **board:** rebuild after a watched directory disappears ([#2630](https://github.com/avivsinai/agent-message-queue/issues/2630)) ([8835e49](https://github.com/avivsinai/agent-message-queue/commit/8835e4908588ad9962b3937098f9cce60412273e))
* **board:** refuse a second watcher on the same board ([#2623](https://github.com/avivsinai/agent-message-queue/issues/2623)) ([f390011](https://github.com/avivsinai/agent-message-queue/commit/f3900118b11d8323a389d4c6af47f04a63567ead))
* **cli:** give stale settlement a full verification budget ([#2631](https://github.com/avivsinai/agent-message-queue/issues/2631)) ([4396113](https://github.com/avivsinai/agent-message-queue/commit/4396113071336474513a014687353265de80e0d8))

## [0.277.0](https://github.com/avivsinai/agent-message-queue/compare/v0.276.0...v0.277.0) (2026-12-16)


### Features

* **board:** answer ordinary agent dialogs from the owner board ([#2564](https://github.com/avivsinai/agent-message-queue/issues/2564)) ([d926339](https://github.com/avivsinai/agent-message-queue/commit/d926339afb5b55b9ffbb8d6a81ad44157d52f726))
* **board:** opt-in daily owner digest from the watch floor pass ([#2620](https://github.com/avivsinai/agent-message-queue/issues/2620)) ([6d70db7](https://github.com/avivsinai/agent-message-queue/commit/6d70db7471df63b661b291940c2b843cf9905757))
* **board:** passkey-signed one-way answers on the live board ([#2549](https://github.com/avivsinai/agent-message-queue/issues/2549)) ([7b0f963](https://github.com/avivsinai/agent-message-queue/commit/7b0f963039c6b56913f99d9575716a8dc720d57d))
* **board:** show unrecorded owner message summary ([#2587](https://github.com/avivsinai/agent-message-queue/issues/2587)) ([c6e3d86](https://github.com/avivsinai/agent-message-queue/commit/c6e3d863bf60af9bf3938779f9036e2c7d7a6ed6))
* **remote:** one owner command to set up prompt capture for a Claude tab ([#2605](https://github.com/avivsinai/agent-message-queue/issues/2605)) ([8f2f457](https://github.com/avivsinai/agent-message-queue/commit/8f2f457db90fed5eeeb9aa95e19e40ed13fff43f))
* **send:** attach local pictures to owner questions ([#2569](https://github.com/avivsinai/agent-message-queue/issues/2569)) ([2bc5036](https://github.com/avivsinai/agent-message-queue/commit/2bc5036ff17e033d170db1317b0fd4700b9fa914))
* **send:** require wake or passive on a status ([#2618](https://github.com/avivsinai/agent-message-queue/issues/2618)) ([45c8891](https://github.com/avivsinai/agent-message-queue/commit/45c889133c52cac0f7bf7e03caaf5f06f08438cf))


### Bug Fixes

* **instruction:** bound promise re-date count and reason size ([#2616](https://github.com/avivsinai/agent-message-queue/issues/2616)) ([760a22b](https://github.com/avivsinai/agent-message-queue/commit/760a22b105d331dee47767c69d23e8384c8b2ee1))
* **wake:** keep a half-typed line for five minutes when a hook delivers the mail ([#2621](https://github.com/avivsinai/agent-message-queue/issues/2621)) ([3d36840](https://github.com/avivsinai/agent-message-queue/commit/3d36840f2bcf83e399d1a325e29f8d687ffa0c35))
* **wake:** reclaim unused Darwin restart stages ([#2619](https://github.com/avivsinai/agent-message-queue/issues/2619)) ([ced1ee4](https://github.com/avivsinai/agent-message-queue/commit/ced1ee409d284e6d9c3071ec94728be37d5975f5))

## [0.276.0](https://github.com/avivsinai/agent-message-queue/compare/v0.275.0...v0.276.0) (2026-12-16)


### Features

* **board:** answer Inbox questions from the keyboard, with an undo hold ([#2550](https://github.com/avivsinai/agent-message-queue/issues/2550)) ([6cc7833](https://github.com/avivsinai/agent-message-queue/commit/6cc7833de890edc9d7e28782dcb14f8159dfbee2))
* **board:** Done and Ask again on owner instructions, Drop read-only until readers upgrade ([#2584](https://github.com/avivsinai/agent-message-queue/issues/2584)) ([8293b99](https://github.com/avivsinai/agent-message-queue/commit/8293b99ed31b1a53dd07d0fec0fe0f4f74ee9b89))
* **board:** optional reminder for owner questions without a deadline ([#2588](https://github.com/avivsinai/agent-message-queue/issues/2588)) ([b2de302](https://github.com/avivsinai/agent-message-queue/commit/b2de3027e286072e1e5a072b419cae8e164a8529))
* **board:** show where owner instructions were typed and who promoted them ([#2594](https://github.com/avivsinai/agent-message-queue/issues/2594)) ([52629f6](https://github.com/avivsinai/agent-message-queue/commit/52629f627aea4c23fa9d8b55484e0cc22180ab8a))
* **cli:** opt-in guidance check for owner questions ([#2593](https://github.com/avivsinai/agent-message-queue/issues/2593)) ([7f3b6b4](https://github.com/avivsinai/agent-message-queue/commit/7f3b6b4034c08dbf0085aacf2d3ba5be2f1d6cd7))
* **gate:** opt-in guard that denies subagent calls without a model ([#2583](https://github.com/avivsinai/agent-message-queue/issues/2583)) ([28e014a](https://github.com/avivsinai/agent-message-queue/commit/28e014a92b2284f23f9a48364956d9f8005ec1b4))
* **gate:** require approval for recursive deletes (opt-in) ([#2595](https://github.com/avivsinai/agent-message-queue/issues/2595)) ([bf2122a](https://github.com/avivsinai/agent-message-queue/commit/bf2122aefc8bb8b5efce9405df96ad1abb59f8a2))
* **instruction:** read and list dated promises on owner instructions (writers off) ([#2590](https://github.com/avivsinai/agent-message-queue/issues/2590)) ([0ac494b](https://github.com/avivsinai/agent-message-queue/commit/0ac494b51ff31d7dad7ed35e4d68450a9dc81c44))
* **instruction:** read owner acceptance of deviated work ([#2607](https://github.com/avivsinai/agent-message-queue/issues/2607)) ([29bdf5f](https://github.com/avivsinai/agent-message-queue/commit/29bdf5f2b40fbe26525ce5b75d6cacc9c262a638))
* **permissions:** prepare owner-approved auto-mode rules (not enabled yet) ([#2551](https://github.com/avivsinai/agent-message-queue/issues/2551)) ([3ad333a](https://github.com/avivsinai/agent-message-queue/commit/3ad333af81fba8bbfccf6a558aad3a13c99e2956))
* **send:** ask for wake or passive on a status ([#2603](https://github.com/avivsinai/agent-message-queue/issues/2603)) ([47ed48f](https://github.com/avivsinai/agent-message-queue/commit/47ed48f0313bcd155489fe9e004aea7d04e38f7b))


### Bug Fixes

* **board:** clarify launch-close action-required logs ([#2610](https://github.com/avivsinai/agent-message-queue/issues/2610)) ([79c21ab](https://github.com/avivsinai/agent-message-queue/commit/79c21abf0500a86b552bf1382c0697a658f2b8ef))
* **board:** keep the public label key after a fresh watch read ([#2614](https://github.com/avivsinai/agent-message-queue/issues/2614)) ([e6f7318](https://github.com/avivsinai/agent-message-queue/commit/e6f731897a0be8084602c81ea99f586408dfde70))
* **board:** send one notice for a shared model outage ([#2598](https://github.com/avivsinai/agent-message-queue/issues/2598)) ([e6113f8](https://github.com/avivsinai/agent-message-queue/commit/e6113f8cf0330ceccb8d4b0d4e266a2979b59332))
* **bridge:** deliver host-addressed mail to the local seat ([#2600](https://github.com/avivsinai/agent-message-queue/issues/2600)) ([91121c6](https://github.com/avivsinai/agent-message-queue/commit/91121c6d49c243c7f7ea7eea8b1f5625aca6f03b))
* **permlearn:** keep task_ref within the format limit and send board answers to the phone ([#2589](https://github.com/avivsinai/agent-message-queue/issues/2589)) ([a57612e](https://github.com/avivsinai/agent-message-queue/commit/a57612eb25780be96e9515a6f3b73634705837d5))
* **remote:** capture owner prompts for configured seats instead of the endpoint mailbox ([#2585](https://github.com/avivsinai/agent-message-queue/issues/2585)) ([5091c0e](https://github.com/avivsinai/agent-message-queue/commit/5091c0eb79d8108f20950d0346edf76ce65cf1c3))
* **remote:** keep stalled prompt capture from delaying seats ([#2609](https://github.com/avivsinai/agent-message-queue/issues/2609)) ([8e3317f](https://github.com/avivsinai/agent-message-queue/commit/8e3317f8ae6f6a4ef905ca0f2e435de1f41b2adf))
* **team:** warn when team list reads another root ([#2586](https://github.com/avivsinai/agent-message-queue/issues/2586)) ([f1c7256](https://github.com/avivsinai/agent-message-queue/commit/f1c725622898d853695dda69a2ff9dbc79b415ca))
* **wake:** do not type into a draft after a queued message is delivered ([#2611](https://github.com/avivsinai/agent-message-queue/issues/2611)) ([541bd38](https://github.com/avivsinai/agent-message-queue/commit/541bd380c5d7cdc09787584e02f481ae20f65ce3))
* **zap:** let owner-evidence files pass the move scanner ([#2606](https://github.com/avivsinai/agent-message-queue/issues/2606)) ([9e5a803](https://github.com/avivsinai/agent-message-queue/commit/9e5a80324d5c3895903ba37cc446d69c4da83370))


### Performance Improvements

* **board:** reuse verified rows in watch replay ([#2613](https://github.com/avivsinai/agent-message-queue/issues/2613)) ([7acc31b](https://github.com/avivsinai/agent-message-queue/commit/7acc31b3125c9c74e6bcd08c33c7d2a2019c423b))
* **remote:** scope the ask scan to the user and bound handles ([#2602](https://github.com/avivsinai/agent-message-queue/issues/2602)) ([ff917fc](https://github.com/avivsinai/agent-message-queue/commit/ff917fcd08882b2ed314cbb079750c61cd5d4091))

## [0.275.0](https://github.com/avivsinai/agent-message-queue/compare/v0.274.0...v0.275.0) (2026-12-15)


### Features

* **board:** distinguish requested and running models ([#2559](https://github.com/avivsinai/agent-message-queue/issues/2559)) ([3ec2f2e](https://github.com/avivsinai/agent-message-queue/commit/3ec2f2e507e5cb3e2ad07e0adfe6285b7113bd8a))
* **board:** read-only Owner instructions view ([#2543](https://github.com/avivsinai/agent-message-queue/issues/2543)) ([66f7c46](https://github.com/avivsinai/agent-message-queue/commit/66f7c4663953ad0e254cbb0367478635c990bbe4))
* **board:** recover interrupted publications ([#2552](https://github.com/avivsinai/agent-message-queue/issues/2552)) ([ba81099](https://github.com/avivsinai/agent-message-queue/commit/ba8109941a0287aedfb1a6ed13e48676e0381bd8))
* **gate:** classify glab MR writes and protect Codex rules, Git hooks and submodule config ([#2525](https://github.com/avivsinai/agent-message-queue/issues/2525)) ([2e651b5](https://github.com/avivsinai/agent-message-queue/commit/2e651b54ec80eba7d312b0739fb0a8d1f2dcdea0))
* **team:** reopen and list declared teams ([#2580](https://github.com/avivsinai/agent-message-queue/issues/2580)) ([ebb71a5](https://github.com/avivsinai/agent-message-queue/commit/ebb71a57623b85f84680501f7ea784f3bf54fca0))
* **zap:** preview one seat worktree ([#2574](https://github.com/avivsinai/agent-message-queue/issues/2574)) ([c6102b7](https://github.com/avivsinai/agent-message-queue/commit/c6102b731aa9e4ccb4023db684971b817ca4480e))


### Bug Fixes

* **board:** isolate invalid mailbox names ([#2579](https://github.com/avivsinai/agent-message-queue/issues/2579)) ([e555667](https://github.com/avivsinai/agent-message-queue/commit/e555667c461c85c428d0952495e03ee3d276c001))
* **board:** pin the project ID during publication recovery ([#2575](https://github.com/avivsinai/agent-message-queue/issues/2575)) ([a461478](https://github.com/avivsinai/agent-message-queue/commit/a461478c3802f1495ad0367d04747bf80def8fd2))
* **cli:** list every supported harness in instruction configure help ([#2565](https://github.com/avivsinai/agent-message-queue/issues/2565)) ([089b73a](https://github.com/avivsinai/agent-message-queue/commit/089b73aacb97fc6f695643415ed7cb3141483f3f))
* **cli:** name reply lookup root and handle ([#2572](https://github.com/avivsinai/agent-message-queue/issues/2572)) ([2ce802f](https://github.com/avivsinai/agent-message-queue/commit/2ce802f6e1875d1ce938aaa188cefea380db0f19))
* **launch:** check the Pi bridge before replacing an exited seat ([#2570](https://github.com/avivsinai/agent-message-queue/issues/2570)) ([436c35a](https://github.com/avivsinai/agent-message-queue/commit/436c35a9a7d554328622fa07ce6a6cca65598d71))
* **launch:** show the replacement command for an exited Rex Codex seat ([#2577](https://github.com/avivsinai/agent-message-queue/issues/2577)) ([1f386ad](https://github.com/avivsinai/agent-message-queue/commit/1f386adffb27cc0728fc05d9dec1b4ad6890ae76))
* **zap:** normalize git+https tracker URLs and prove broker probe ([#2562](https://github.com/avivsinai/agent-message-queue/issues/2562)) ([#2576](https://github.com/avivsinai/agent-message-queue/issues/2576)) ([5451d21](https://github.com/avivsinai/agent-message-queue/commit/5451d2191a065db83b591dcca58847ffab615718))
* **zap:** report tracker schema mismatch ([#2568](https://github.com/avivsinai/agent-message-queue/issues/2568)) ([a476ed5](https://github.com/avivsinai/agent-message-queue/commit/a476ed55bcd0fd26e8de0595d39f06578d7fbac1)), closes [#2562](https://github.com/avivsinai/agent-message-queue/issues/2562)


### Performance Improvements

* **board:** release grouping links after a watcher reload ([#2567](https://github.com/avivsinai/agent-message-queue/issues/2567)) ([40d6621](https://github.com/avivsinai/agent-message-queue/commit/40d66213254ecc8d6d9f581f5abe83acd4d638bf))

## [0.274.0](https://github.com/avivsinai/agent-message-queue/compare/v0.273.0...v0.274.0) (2026-12-15)


### Features

* **board:** faster owner path with a tab count and blocking notices ([#2540](https://github.com/avivsinai/agent-message-queue/issues/2540)) ([9d5880e](https://github.com/avivsinai/agent-message-queue/commit/9d5880ef0970e2cdbfe3f183ac4bfc2f6ed7825e))
* **board:** owner away periods pause owner-question deadlines ([#2533](https://github.com/avivsinai/agent-message-queue/issues/2533)) ([c8b87b3](https://github.com/avivsinai/agent-message-queue/commit/c8b87b3c33dedbd99faee3344752e740b8ab4842))
* **board:** register and replace an owner passkey in macOS Keychain ([#2538](https://github.com/avivsinai/agent-message-queue/issues/2538)) ([ceb34d4](https://github.com/avivsinai/agent-message-queue/commit/ceb34d4c5f7348b4c946ecd5d032238b935ec4e0))
* **board:** show look-for, effort and preview links on Inbox cards ([#2536](https://github.com/avivsinai/agent-message-queue/issues/2536)) ([0811e8b](https://github.com/avivsinai/agent-message-queue/commit/0811e8be8ae0f0436d49b327391ebcc65cae6a9d))
* **board:** show triage in the terminal Inbox view ([#2542](https://github.com/avivsinai/agent-message-queue/issues/2542)) ([28b2f86](https://github.com/avivsinai/agent-message-queue/commit/28b2f86e2728b6f0f0a7908a538cb05ec6859623))
* **gate:** bind a merge approval to the PR head commit ([#2494](https://github.com/avivsinai/agent-message-queue/issues/2494)) ([e7ffaed](https://github.com/avivsinai/agent-message-queue/commit/e7ffaed5ecd1803e777117ad8ac9f9bea159fc29))
* **instructions:** capture owner terminal prompts as verified evidence ([#2141](https://github.com/avivsinai/agent-message-queue/issues/2141)) ([17bae1a](https://github.com/avivsinai/agent-message-queue/commit/17bae1a76e32bee9720be302b684b0d2ba89b80d))
* **permlearn:** ask and remember permission choices ([#2527](https://github.com/avivsinai/agent-message-queue/issues/2527)) ([2048052](https://github.com/avivsinai/agent-message-queue/commit/20480524cfa787dd5c5d01b18891056978e7ca9e))
* **pi:** capture typed owner input through verified IPC ([#2546](https://github.com/avivsinai/agent-message-queue/issues/2546)) ([592dfe0](https://github.com/avivsinai/agent-message-queue/commit/592dfe03a8d87e22b47298af77da39260a408807))
* **team:** declare an existing unmanaged fleet ([#2483](https://github.com/avivsinai/agent-message-queue/issues/2483)) ([b6ade2e](https://github.com/avivsinai/agent-message-queue/commit/b6ade2e8997617bdb761576996e899d4066076bf))


### Bug Fixes

* **board:** do not suggest coder work to consultant seats ([#2530](https://github.com/avivsinai/agent-message-queue/issues/2530)) ([74eec3c](https://github.com/avivsinai/agent-message-queue/commit/74eec3ca4861ae943f490ffe3e9ec37a0dd5c40d))
* **board:** keep away-paused decisions through pruning ([#2545](https://github.com/avivsinai/agent-message-queue/issues/2545)) ([aab29bf](https://github.com/avivsinai/agent-message-queue/commit/aab29bfa2c412e6d261dd26ef69314ad37f4023d))
* **board:** keep recorded role-less seats on the Team chart ([#2531](https://github.com/avivsinai/agent-message-queue/issues/2531)) ([b23f234](https://github.com/avivsinai/agent-message-queue/commit/b23f234c476346c3e92e437165607257db482f63))
* **board:** read a successful amq command's output to EOF ([#2476](https://github.com/avivsinai/agent-message-queue/issues/2476)) ([797389d](https://github.com/avivsinai/agent-message-queue/commit/797389d56113fb03427f3e87c3b837e7a2a53460))
* **cli:** order owner-send and handoff locks by directory identity ([#2556](https://github.com/avivsinai/agent-message-queue/issues/2556)) ([1afcf22](https://github.com/avivsinai/agent-message-queue/commit/1afcf22b67ba866e6e8c1d584baf87ea4cc95744))
* **format:** refuse non-ASCII hosts in triage links ([#2539](https://github.com/avivsinai/agent-message-queue/issues/2539)) ([daede7c](https://github.com/avivsinai/agent-message-queue/commit/daede7c33b2e0ca6da6ec5b92f6825cb50e6565a))
* **gate:** classify glab mr commands that pass the global -R or --repo flag ([#2555](https://github.com/avivsinai/agent-message-queue/issues/2555)) ([799ee4d](https://github.com/avivsinai/agent-message-queue/commit/799ee4d4858c9493031b4131cdabbd317f22140e))
* **gate:** see through symlinks that point to the primary checkout ([#2434](https://github.com/avivsinai/agent-message-queue/issues/2434)) ([c537ec6](https://github.com/avivsinai/agent-message-queue/commit/c537ec625c261f6245f9655e63cc25dca14f6c18))
* **gate:** use one secret pattern set for send warnings and board redaction ([#2532](https://github.com/avivsinai/agent-message-queue/issues/2532)) ([e488f5b](https://github.com/avivsinai/agent-message-queue/commit/e488f5bc89d3e4ef78eed5bcf0504d556bc60ce6))
* **keepalive:** preserve executable target permissions ([#2554](https://github.com/avivsinai/agent-message-queue/issues/2554)) ([d1e4c74](https://github.com/avivsinai/agent-message-queue/commit/d1e4c74816fcf66a50efcb1c22a2772b60f1eddd))
* **remote:** fence failed mirror decisions ([#2547](https://github.com/avivsinai/agent-message-queue/issues/2547)) ([3345ac3](https://github.com/avivsinai/agent-message-queue/commit/3345ac3bdb99c46ff93b0639c4b6a59dddfe0bab))
* **remote:** keep reconcile from rejecting a request whose admission is still running ([#2526](https://github.com/avivsinai/agent-message-queue/issues/2526)) ([1d39c1b](https://github.com/avivsinai/agent-message-queue/commit/1d39c1b0605f3e906d5d93c1b3a9201925845d8f))
* **remote:** refuse a phone reply to a pruned question instead of routing it as input ([#2490](https://github.com/avivsinai/agent-message-queue/issues/2490)) ([bf8c7fc](https://github.com/avivsinai/agent-message-queue/commit/bf8c7fcb77865c3aea1fdfde3e9b6fc25a9fdb36))
* **remote:** stop sender work and test servers on shutdown ([#2534](https://github.com/avivsinai/agent-message-queue/issues/2534)) ([bbefd02](https://github.com/avivsinai/agent-message-queue/commit/bbefd024df1673f39e79738b6ac2f3c34341293b))


### Performance Improvements

* **board:** reduce watcher CPU by reusing unchanged thread evidence ([#2535](https://github.com/avivsinai/agent-message-queue/issues/2535)) ([ce2bc9f](https://github.com/avivsinai/agent-message-queue/commit/ce2bc9fed047f06369ffb25ad3e9a9830ab81a65))
* **remote:** reuse settled ask headers ([#2557](https://github.com/avivsinai/agent-message-queue/issues/2557)) ([10d166d](https://github.com/avivsinai/agent-message-queue/commit/10d166d47b95d4ffd344c357abe12fb049ce28fc))

## [0.273.0](https://github.com/avivsinai/agent-message-queue/compare/v0.272.0...v0.273.0) (2026-12-14)


### Features

* **board:** key public board labels to one installation ([#2498](https://github.com/avivsinai/agent-message-queue/issues/2498)) ([9329459](https://github.com/avivsinai/agent-message-queue/commit/93294592ae9a93aa398b0cdad5e082b0a11618c7))
* **board:** refuse board writes from agent sessions ([#2491](https://github.com/avivsinai/agent-message-queue/issues/2491)) ([6ab1722](https://github.com/avivsinai/agent-message-queue/commit/6ab17227b55196e45208da3eaf7b4b991e78a23a))
* **board:** show open teams as an organization chart ([#2495](https://github.com/avivsinai/agent-message-queue/issues/2495)) ([9319ef5](https://github.com/avivsinai/agent-message-queue/commit/9319ef58847694d0666a329f406e19bea6e21e75))
* **gate:** ask before changing the shared main checkout while seats exist ([#2418](https://github.com/avivsinai/agent-message-queue/issues/2418)) ([a0f654b](https://github.com/avivsinai/agent-message-queue/commit/a0f654b4497bea37d201601bdae35e0f6da6e2e7))
* **launch:** mark managed Pi seats with their session ID ([#2524](https://github.com/avivsinai/agent-message-queue/issues/2524)) ([059c201](https://github.com/avivsinai/agent-message-queue/commit/059c2018911b4d2fadaca8c13abbd86541e61acd))
* **thread:** settle a question with a newer owner chat message ([#2448](https://github.com/avivsinai/agent-message-queue/issues/2448)) ([2d90447](https://github.com/avivsinai/agent-message-queue/commit/2d904479a2558db984fcbe50c368f1995959eb4f))


### Bug Fixes

* **remote:** refuse unreadable settled questions ([#2528](https://github.com/avivsinai/agent-message-queue/issues/2528)) ([38bcd92](https://github.com/avivsinai/agent-message-queue/commit/38bcd927649c11a6d16e8f344c78216392ff0eb5))
* **swarm:** deliver task changes made while the bridge was down ([#2463](https://github.com/avivsinai/agent-message-queue/issues/2463)) ([153933b](https://github.com/avivsinai/agent-message-queue/commit/153933bb51398c5911cdf0179af3450a9b1d30f0))

## [0.272.0](https://github.com/avivsinai/agent-message-queue/compare/v0.271.0...v0.272.0) (2026-12-14)


### Bug Fixes

* **board:** report a failed owner validation instead of 'identity changed' ([#2497](https://github.com/avivsinai/agent-message-queue/issues/2497)) ([4b97d6e](https://github.com/avivsinai/agent-message-queue/commit/4b97d6e80560f446fa22642cbc0b6516dd1c67d5))
* **zap:** allow verified Remote login services on idle project transfers ([#2521](https://github.com/avivsinai/agent-message-queue/issues/2521)) ([cc401c6](https://github.com/avivsinai/agent-message-queue/commit/cc401c68fb844d28cf53faa6e55f09e9c51f01c4))

## [0.271.0](https://github.com/avivsinai/agent-message-queue/compare/v0.270.0...v0.271.0) (2026-12-14)


### Bug Fixes

* **board:** read Codex goals when an empty WAL has no shared-memory file ([#2518](https://github.com/avivsinai/agent-message-queue/issues/2518)) ([430f5e9](https://github.com/avivsinai/agent-message-queue/commit/430f5e988a4f60ef2b816c37ce8f94cfaf3d63e9))
* **zap:** provision mailboxes before opening a transferred project ([#2519](https://github.com/avivsinai/agent-message-queue/issues/2519)) ([f226ae7](https://github.com/avivsinai/agent-message-queue/commit/f226ae7d9306d203f4df30e8f590839a7bcf5dba))


### Performance Improvements

* **board:** bound the watcher’s retained thread prefixes ([#2517](https://github.com/avivsinai/agent-message-queue/issues/2517)) ([bf7a8d7](https://github.com/avivsinai/agent-message-queue/commit/bf7a8d7fcd8c35ac2a83ed79689b2fe70a0d8de3))

## [0.270.0](https://github.com/avivsinai/agent-message-queue/compare/v0.269.0...v0.270.0) (2026-12-14)


### Features

* **zap:** ship the project transfer companion on macOS and Linux ([#2515](https://github.com/avivsinai/agent-message-queue/issues/2515)) ([2dbfd44](https://github.com/avivsinai/agent-message-queue/commit/2dbfd4402624f5d47bb394b35c9b4c1cd8313f3d))

## [0.269.0](https://github.com/avivsinai/agent-message-queue/compare/v0.268.0...v0.269.0) (2026-12-14)


### Features

* **zap:** print the destination registration command on the source ([#2512](https://github.com/avivsinai/agent-message-queue/issues/2512)) ([12d3152](https://github.com/avivsinai/agent-message-queue/commit/12d315206f560a38f5bf38036c26742a950be5a4))
* **zap:** reclaim or fork a checkpoint after permanent host loss ([#2510](https://github.com/avivsinai/agent-message-queue/issues/2510)) ([c703506](https://github.com/avivsinai/agent-message-queue/commit/c70350692bc11f70e07d8e57ea14733b1806bf4c))
* **zap:** return an environment on the original authenticated connection ([#2509](https://github.com/avivsinai/agent-message-queue/issues/2509)) ([f1a570b](https://github.com/avivsinai/agent-message-queue/commit/f1a570b6375cae13faec2e5b33dbaf3242fecb07))

## [0.268.0](https://github.com/avivsinai/agent-message-queue/compare/v0.267.0...v0.268.0) (2026-12-14)


### Features

* **board:** count owner questions asked through AMQ against questions left in chat ([#2419](https://github.com/avivsinai/agent-message-queue/issues/2419)) ([b58f6ab](https://github.com/avivsinai/agent-message-queue/commit/b58f6abd22510ab575a40fb98c3cc92d9213daf6))
* **board:** opt-in macOS popup for blocking owner questions ([#2467](https://github.com/avivsinai/agent-message-queue/issues/2467)) ([64564c3](https://github.com/avivsinai/agent-message-queue/commit/64564c3678273623ebe9e3b3e15ed5a5b37e750a))
* **cli:** consultants message only their lead and the owner ([#2427](https://github.com/avivsinai/agent-message-queue/issues/2427)) ([be161a6](https://github.com/avivsinai/agent-message-queue/commit/be161a6a5d8ef2def427b7039089b3b4b0b544e4))
* **gate:** ask before pushing a branch another worktree has checked out ([#2480](https://github.com/avivsinai/agent-message-queue/issues/2480)) ([d367648](https://github.com/avivsinai/agent-message-queue/commit/d36764855e2b5eef529b9ef0bf5b6f8397b94234))
* **launch:** name Pi seats without bridge evidence ([#2486](https://github.com/avivsinai/agent-message-queue/issues/2486)) ([adf126c](https://github.com/avivsinai/agent-message-queue/commit/adf126c0dd60a1ed372b5694d5bdf890ea8d4996))
* **setup:** provision external mailboxes without launching seats ([#2502](https://github.com/avivsinai/agent-message-queue/issues/2502)) ([1010d08](https://github.com/avivsinai/agent-message-queue/commit/1010d08d3fd221c7ce2c2abf65c9cbb2821f5ed0)), closes [#2496](https://github.com/avivsinai/agent-message-queue/issues/2496)
* **zap:** archive a reclaimed checkpoint before reopening mail ([#2504](https://github.com/avivsinai/agent-message-queue/issues/2504)) ([139596b](https://github.com/avivsinai/agent-message-queue/commit/139596b60e0056190d6b11fabdba3d8c6aca9664))
* **zap:** build the destination preparation plan ([#2471](https://github.com/avivsinai/agent-message-queue/issues/2471)) ([76e73fd](https://github.com/avivsinai/agent-message-queue/commit/76e73fde831f7ac7581fd517f51e52f8659a5d75))
* **zap:** pull role-reversal wire protocol ([#2469](https://github.com/avivsinai/agent-message-queue/issues/2469)) ([609668f](https://github.com/avivsinai/agent-message-queue/commit/609668f37e204eeb74febc0ab9edd5e861adae7d))
* **zap:** reclaim a retired owner with terminal attestations ([#2472](https://github.com/avivsinai/agent-message-queue/issues/2472)) ([21c7529](https://github.com/avivsinai/agent-message-queue/commit/21c75298a4bcc784d4e1d7ce13b55a5cda08fdf3))
* **zap:** replay prepared destination activation ([#2464](https://github.com/avivsinai/agent-message-queue/issues/2464)) ([7421533](https://github.com/avivsinai/agent-message-queue/commit/7421533594acfaa9e7b5e61dd04cc1c8bb4a5e31))
* **zap:** report peer pending transfers in plan ([#2475](https://github.com/avivsinai/agent-message-queue/issues/2475)) ([f6d3f8a](https://github.com/avivsinai/agent-message-queue/commit/f6d3f8ad2b7318ce8fc55b078a0d5a939c7ab9a8))
* **zap:** resume source transfers and keep unconfirmed aborts pending ([#2505](https://github.com/avivsinai/agent-message-queue/issues/2505)) ([27d93f6](https://github.com/avivsinai/agent-message-queue/commit/27d93f60fbd349f174f0f5da662cf2a5d234ce58))
* **zap:** settle a pending abort when the peer is permanently gone ([#2506](https://github.com/avivsinai/agent-message-queue/issues/2506)) ([a48a65d](https://github.com/avivsinai/agent-message-queue/commit/a48a65dd7d3e1262d1e0036a02e28bc5d400ae7f))


### Bug Fixes

* **board:** avoid excessive garbage collection in long-running watches ([#2500](https://github.com/avivsinai/agent-message-queue/issues/2500)) ([f38ab16](https://github.com/avivsinai/agent-message-queue/commit/f38ab16abc41c7a2fff23cce1a1b36e0ccffd2dd))
* **cli:** list launchers, select a session in who and explain gate hook repair ([#2499](https://github.com/avivsinai/agent-message-queue/issues/2499)) ([0b78cbe](https://github.com/avivsinai/agent-message-queue/commit/0b78cbe47c17183236d0ee76037543bf195eb6d0)), closes [#2496](https://github.com/avivsinai/agent-message-queue/issues/2496)
* **gate:** mask JSON secret values whose key name is Unicode-escaped ([#2488](https://github.com/avivsinai/agent-message-queue/issues/2488)) ([8d4c1a9](https://github.com/avivsinai/agent-message-queue/commit/8d4c1a90a0a54df0235bca097efc04b840763340))
* **launch:** key seat bindings to stable machine identity ([#2479](https://github.com/avivsinai/agent-message-queue/issues/2479)) ([9aef939](https://github.com/avivsinai/agent-message-queue/commit/9aef9390eb2d2405d3f2aa5ab8034a6c1abe02db))
* **launch:** recreate moved layouts from local declarations ([#2478](https://github.com/avivsinai/agent-message-queue/issues/2478)) ([d28f648](https://github.com/avivsinai/agent-message-queue/commit/d28f648b3e6abafd7d013143a470fef119cae72e))
* **permlearn:** give each long MCP tool its own learning key ([#2489](https://github.com/avivsinai/agent-message-queue/issues/2489)) ([cf94971](https://github.com/avivsinai/agent-message-queue/commit/cf94971627653ecdb2464785f30e33cd8988fa30))
* **permlearn:** mask JSON, pw and post-separator secrets in learned patterns ([#2473](https://github.com/avivsinai/agent-message-queue/issues/2473)) ([8bfa7de](https://github.com/avivsinai/agent-message-queue/commit/8bfa7deccb9e0428700d5f5cf2d8bec2b2007fb0))
* **zap:** resume a transfer from the last durable source record ([#2507](https://github.com/avivsinai/agent-message-queue/issues/2507)) ([d0148fe](https://github.com/avivsinai/agent-message-queue/commit/d0148fe12db1ca2c4beb98b6fb193153f305282e))


### Performance Improvements

* **board:** build model-history seat attribution once per history ([#2482](https://github.com/avivsinai/agent-message-queue/issues/2482)) ([8cdb7e5](https://github.com/avivsinai/agent-message-queue/commit/8cdb7e5d257f6fed9b62c67039a91b053707002c))
* **board:** reuse indexed message fields in the watch cache ([#2503](https://github.com/avivsinai/agent-message-queue/issues/2503)) ([cf774fa](https://github.com/avivsinai/agent-message-queue/commit/cf774fabd884b58bfa521af79b89cd4eb43263e0))
* **zap:** reuse Git configuration during worktree transfers ([#2508](https://github.com/avivsinai/agent-message-queue/issues/2508)) ([125d973](https://github.com/avivsinai/agent-message-queue/commit/125d97311a1e95eb4f189299fee6cbe04e72fe45))

## [0.267.0](https://github.com/avivsinai/agent-message-queue/compare/v0.266.0...v0.267.0) (2026-12-13)


### Features

* **cli:** add look-for, effort and preview links to owner questions ([#2445](https://github.com/avivsinai/agent-message-queue/issues/2445)) ([7dd8413](https://github.com/avivsinai/agent-message-queue/commit/7dd84136d4a897a245322a25137531cf254640a8))
* **cli:** add zap companion front door ([#2437](https://github.com/avivsinai/agent-message-queue/issues/2437)) ([d3c273e](https://github.com/avivsinai/agent-message-queue/commit/d3c273e4d802aeaa248828af6c094c2274a403d6))
* **gate:** record ask and deny patterns for permission learning ([#2450](https://github.com/avivsinai/agent-message-queue/issues/2450)) ([73bb9e2](https://github.com/avivsinai/agent-message-queue/commit/73bb9e2554d15dff578b4c9fb13d2a8a7113a458))
* **remote:** default Buzz sessions to agent-to-human ([#2414](https://github.com/avivsinai/agent-message-queue/issues/2414)) ([bede6b2](https://github.com/avivsinai/agent-message-queue/commit/bede6b200f22b6c9923c319f0661e27381a619d1))
* **remote:** show a decision's options on the phone and accept a number or label ([#2433](https://github.com/avivsinai/agent-message-queue/issues/2433)) ([8af10a3](https://github.com/avivsinai/agent-message-queue/commit/8af10a379692d3e926307d3b0852fc926142cfc0))
* **workspace:** verify worktree artifact closure in a private repo ([#2446](https://github.com/avivsinai/agent-message-queue/issues/2446)) ([253c848](https://github.com/avivsinai/agent-message-queue/commit/253c8489865265864715197fc3f3edca99be9ef8))
* **zap:** add A18 destination handoffs ([#2458](https://github.com/avivsinai/agent-message-queue/issues/2458)) ([28d61ba](https://github.com/avivsinai/agent-message-queue/commit/28d61ba65553186349bd4f51e356f26d32003203))
* **zap:** add pinned-peer wire transport ([#2451](https://github.com/avivsinai/agent-message-queue/issues/2451)) ([5ad1610](https://github.com/avivsinai/agent-message-queue/commit/5ad1610ea16d49c334429d4fb5730ae29016e90a))
* **zap:** destination prepare handler through the prepared record ([#2461](https://github.com/avivsinai/agent-message-queue/issues/2461)) ([e5b0585](https://github.com/avivsinai/agent-message-queue/commit/e5b05857d3b1d0d1cf313d58aa3b1ab597156c44))
* **zap:** detect writers older than slot registration ([#2443](https://github.com/avivsinai/agent-message-queue/issues/2443)) ([500da3a](https://github.com/avivsinai/agent-message-queue/commit/500da3ab7d883619989877eeba39f60ab50666a1))
* **zap:** fence source writes until transfer resolution ([#2452](https://github.com/avivsinai/agent-message-queue/issues/2452)) ([f8e4ddd](https://github.com/avivsinai/agent-message-queue/commit/f8e4dddba56c933358c83271f4b084db9c463ef5))
* **zap:** plan transfers without writes ([#2462](https://github.com/avivsinai/agent-message-queue/issues/2462)) ([877092d](https://github.com/avivsinai/agent-message-queue/commit/877092df406c72d202952de2f08d857db72a13ac))
* **zap:** record transfer decisions and show safe recovery steps ([#2432](https://github.com/avivsinai/agent-message-queue/issues/2432)) ([ecd03dd](https://github.com/avivsinai/agent-message-queue/commit/ecd03dd5e9ea4b92d435f827df9d18a3700cbe68))
* **zap:** register persistent environment slots ([#2442](https://github.com/avivsinai/agent-message-queue/issues/2442)) ([fea8a9f](https://github.com/avivsinai/agent-message-queue/commit/fea8a9f119ed0acb9b645ed901cb7bb6fb89fb37))
* **zap:** restore destination admission from durable transfer evidence ([#2455](https://github.com/avivsinai/agent-message-queue/issues/2455)) ([3fa2311](https://github.com/avivsinai/agent-message-queue/commit/3fa2311bf21107099d7e02a1c46e187582cf7250))
* **zap:** save a paused queue family and stage an offline copy ([#2413](https://github.com/avivsinai/agent-message-queue/issues/2413)) ([953fe37](https://github.com/avivsinai/agent-message-queue/commit/953fe37288e6a426cbf70716834c145e7d97c666))
* **zapstate:** stream verified archive entries to staging ([#2456](https://github.com/avivsinai/agent-message-queue/issues/2456)) ([3662de6](https://github.com/avivsinai/agent-message-queue/commit/3662de6d5b145286e097ffecc2095c2ec1d729d9))


### Bug Fixes

* **board:** gate PR edits on the selected bead ([#2398](https://github.com/avivsinai/agent-message-queue/issues/2398)) ([e89b160](https://github.com/avivsinai/agent-message-queue/commit/e89b160202d0104daedba0a6113c79146e204641))
* **board:** settle stale requests from a symlinked root ([#2421](https://github.com/avivsinai/agent-message-queue/issues/2421)) ([10eb6b8](https://github.com/avivsinai/agent-message-queue/commit/10eb6b828aae0e6be4c6c3f758671f0028a38965))
* **dispatch:** explain untyped review refusals ([#2453](https://github.com/avivsinai/agent-message-queue/issues/2453)) ([eedd16d](https://github.com/avivsinai/agent-message-queue/commit/eedd16dec7d5b33e67bac0bff9dac337e46d7af7))
* **gate:** ask when a git push ref holds a shell expansion ([#2457](https://github.com/avivsinai/agent-message-queue/issues/2457)) ([7a1809d](https://github.com/avivsinai/agent-message-queue/commit/7a1809d1aeb5f51021636e698f099741e4c62693))
* **remote:** clarify legacy mirror people hint ([#2454](https://github.com/avivsinai/agent-message-queue/issues/2454)) ([95b2097](https://github.com/avivsinai/agent-message-queue/commit/95b20971d26aa648a908df5661e3e31b97a388ef))
* **remote:** state only Buzz reply delivery facts ([#2424](https://github.com/avivsinai/agent-message-queue/issues/2424)) ([08fcdf5](https://github.com/avivsinai/agent-message-queue/commit/08fcdf5a00092b1b9bfc779dffafa5012d9cd125))
* say when a platform check did not run instead of reporting success ([#2415](https://github.com/avivsinai/agent-message-queue/issues/2415)) ([b418759](https://github.com/avivsinai/agent-message-queue/commit/b418759bea2cc0dc5fde3af687276849574f7caf))
* **service:** preserve installer tool paths ([#2408](https://github.com/avivsinai/agent-message-queue/issues/2408)) ([11401d7](https://github.com/avivsinai/agent-message-queue/commit/11401d7e55977e088285fff66f98009b3d6648e9))
* **workspace:** verify bundled head and index refs before worktree import ([#2439](https://github.com/avivsinai/agent-message-queue/issues/2439)) ([49189e1](https://github.com/avivsinai/agent-message-queue/commit/49189e1cbcd749ce85ff1eb6aa4ca13f09bf6c11))
* **zap:** export paused queues with local bridge peers ([#2426](https://github.com/avivsinai/agent-message-queue/issues/2426)) ([09c5dd6](https://github.com/avivsinai/agent-message-queue/commit/09c5dd650baf495f1ca0b22c56014d2fd7768106))


### Performance Improvements

* **board:** retain reduced history prefixes ([#2460](https://github.com/avivsinai/agent-message-queue/issues/2460)) ([4129f13](https://github.com/avivsinai/agent-message-queue/commit/4129f137e61089c8439a2a9fad9e5323c75899c8))

## [0.266.0](https://github.com/avivsinai/agent-message-queue/compare/v0.265.0...v0.266.0) (2026-12-13)


### Features

* **board:** group simultaneous seat failures ([#2400](https://github.com/avivsinai/agent-message-queue/issues/2400)) ([1245b1b](https://github.com/avivsinai/agent-message-queue/commit/1245b1bb194accd17ad8662190ab5df052e49190))
* **cli:** warn when an outgoing message body looks like a secret ([#2395](https://github.com/avivsinai/agent-message-queue/issues/2395)) ([469345f](https://github.com/avivsinai/agent-message-queue/commit/469345f1843fe8e0ac520fc32fad3a5261f36fe6))
* **launch:** lay out consultants in Ghostty from measured columns ([#2390](https://github.com/avivsinai/agent-message-queue/issues/2390)) ([04037fa](https://github.com/avivsinai/agent-message-queue/commit/04037fa8d001ce8bdf8bb61b47ecdaeb86efe5c7))
* **zapgate:** add the zap slot admission gate and amq-zap slot lifecycle ([#2256](https://github.com/avivsinai/agent-message-queue/issues/2256)) ([87e9965](https://github.com/avivsinai/agent-message-queue/commit/87e99651786a5dfe7f6ae8e395d5fc4093a0e885))


### Bug Fixes

* **launch:** name managed codex conversations after the seat ([#2399](https://github.com/avivsinai/agent-message-queue/issues/2399)) ([7862a18](https://github.com/avivsinai/agent-message-queue/commit/7862a18a2681102a0479c309c7043cbaca2a89b9))
* **launch:** put a recovered Ghostty consultant back in the consultant row ([#2401](https://github.com/avivsinai/agent-message-queue/issues/2401)) ([e2d3506](https://github.com/avivsinai/agent-message-queue/commit/e2d350682b49be0da50c696976650684c90534ae))

## [0.265.0](https://github.com/avivsinai/agent-message-queue/compare/v0.264.0...v0.265.0) (2026-12-13)


### Features

* **board:** create a team from the Team page ([#2371](https://github.com/avivsinai/agent-message-queue/issues/2371)) ([4fe7d53](https://github.com/avivsinai/agent-message-queue/commit/4fe7d53e6a836114bed56ff5ac65ecf75728390d))
* **board:** deliver standing orders to the seats they address ([#2386](https://github.com/avivsinai/agent-message-queue/issues/2386)) ([3021dd2](https://github.com/avivsinai/agent-message-queue/commit/3021dd278a516c562384396304473d861fd1ea07))
* **board:** put team launch controls on each Team page ([#2384](https://github.com/avivsinai/agent-message-queue/issues/2384)) ([1552be8](https://github.com/avivsinai/agent-message-queue/commit/1552be88cb8c817064c0ca20093206cde6b76b6e))
* **board:** show action-gate state and let the owner deny from the board ([#2388](https://github.com/avivsinai/agent-message-queue/issues/2388)) ([e59a13a](https://github.com/avivsinai/agent-message-queue/commit/e59a13ab8c3f14d22bdb69e0c91c8f23596ed254))
* **cli:** tell live seats when AMQ or its skills change ([#2381](https://github.com/avivsinai/agent-message-queue/issues/2381)) ([1b4cb62](https://github.com/avivsinai/agent-message-queue/commit/1b4cb6221c2a65fb3717c7b2f7e096feff505c18))
* **doctor:** self-test the installed one-way action gate ([#2383](https://github.com/avivsinai/agent-message-queue/issues/2383)) ([4056234](https://github.com/avivsinai/agent-message-queue/commit/405623402bb8b16b431774eb71e2f2f37d23420e))
* **gate:** keep a private log of gate decisions ([#2375](https://github.com/avivsinai/agent-message-queue/issues/2375)) ([756671e](https://github.com/avivsinai/agent-message-queue/commit/756671e16d5321c81cee53ba8ee731c907baacd9))
* **gate:** owner-signed phone approval for no-prompt modes ([#2376](https://github.com/avivsinai/agent-message-queue/issues/2376)) ([96b9ecf](https://github.com/avivsinai/agent-message-queue/commit/96b9ecfb6bd09cedb96cf545c5d66051d8598ef7))
* **launch:** declare several numbered consultants ([#2374](https://github.com/avivsinai/agent-message-queue/issues/2374)) ([921b0cf](https://github.com/avivsinai/agent-message-queue/commit/921b0cfc2236c7920b73132daf9aac6f6cd676c2))
* **launch:** let the operator opt in to Pi's process-local approve flag ([#2389](https://github.com/avivsinai/agent-message-queue/issues/2389)) ([2c8d25d](https://github.com/avivsinai/agent-message-queue/commit/2c8d25d0052c6629e751178f406ed62d12fc90fb))
* **launch:** refuse a seat whose one-way action gate is not loaded ([#2387](https://github.com/avivsinai/agent-message-queue/issues/2387)) ([6bed8aa](https://github.com/avivsinai/agent-message-queue/commit/6bed8aabb07f5a23ee32f2e50132e13ac64a79a4))
* **launch:** remove safe worktrees when a team closes ([#2382](https://github.com/avivsinai/agent-message-queue/issues/2382)) ([5dc75a0](https://github.com/avivsinai/agent-message-queue/commit/5dc75a0bec276d3892d909f07906caf5d162365b))
* **release:** add read-only post-publication release verifier ([#2379](https://github.com/avivsinai/agent-message-queue/issues/2379)) ([1033e09](https://github.com/avivsinai/agent-message-queue/commit/1033e096bfb71ed835f8f121b9537b5f0494c816))
* **release:** add single-command release PR check ([#2377](https://github.com/avivsinai/agent-message-queue/issues/2377)) ([61935d9](https://github.com/avivsinai/agent-message-queue/commit/61935d925ea2177e7080125f3d4d9b898fba7646))


### Bug Fixes

* **board:** name the setup command when the board store is missing ([#2391](https://github.com/avivsinai/agent-message-queue/issues/2391)) ([bb9f5aa](https://github.com/avivsinai/agent-message-queue/commit/bb9f5aa78f828ca639c8f9b3939c9722899d8d39))
* **board:** refuse owner sends to a closed team record ([#2385](https://github.com/avivsinai/agent-message-queue/issues/2385)) ([d02fa05](https://github.com/avivsinai/agent-message-queue/commit/d02fa057fb04d97fba8cbe6126a63064f252008f))
* **board:** report two distinct owner dispatch refusals ([#2380](https://github.com/avivsinai/agent-message-queue/issues/2380)) ([bb5d0d0](https://github.com/avivsinai/agent-message-queue/commit/bb5d0d09aaf33204ccfbcb1b1b7379517a7c9015))

## [0.264.0](https://github.com/avivsinai/agent-message-queue/compare/v0.263.1...v0.264.0) (2026-12-12)


### Features

* **board:** exact per-task cost in model history ([#2315](https://github.com/avivsinai/agent-message-queue/issues/2315)) ([ec9c919](https://github.com/avivsinai/agent-message-queue/commit/ec9c919e68f3100f94d9748d462b1fea163011ac))


### Bug Fixes

* **board:** exclude retired beads tasks from the bare task_ref binding ([#2370](https://github.com/avivsinai/agent-message-queue/issues/2370)) ([26c9873](https://github.com/avivsinai/agent-message-queue/commit/26c98730db1f8cb9d3b93bd5dd6b6d61c4c42970))
* **ownerproof:** detect two more agent session markers ([#2372](https://github.com/avivsinai/agent-message-queue/issues/2372)) ([ae30bea](https://github.com/avivsinai/agent-message-queue/commit/ae30bea76b18c1e9ba50e657110a0ea357f53453))

## [0.263.1](https://github.com/avivsinai/agent-message-queue/compare/v0.263.0...v0.263.1) (2026-12-12)


### Features

* **board:** show the final-GO approval time separate from the landing record ([#2362](https://github.com/avivsinai/agent-message-queue/issues/2362)) ([09121ed](https://github.com/avivsinai/agent-message-queue/commit/09121ed91c8164a6a9092cc3708e5e2637c7325f))


### Bug Fixes

* **board:** guard nil plan.Now in confirmReadinessHead ([#2364](https://github.com/avivsinai/agent-message-queue/issues/2364)) ([b5e6764](https://github.com/avivsinai/agent-message-queue/commit/b5e6764478ad0cb4d8d39e255038b9b75a8dcf10))
* **board:** resolve bare bead item id in the request task index ([#2365](https://github.com/avivsinai/agent-message-queue/issues/2365)) ([382b854](https://github.com/avivsinai/agent-message-queue/commit/382b854ac28d8f3c049a5d43277ab49dfb07d1ce))
* **usage:** skip unrelated history partition records ([#2363](https://github.com/avivsinai/agent-message-queue/issues/2363)) ([9c3baae](https://github.com/avivsinai/agent-message-queue/commit/9c3baaeffcd8e29ae528878d568b5f16a91c04ae))

## [0.263.0](https://github.com/avivsinai/agent-message-queue/compare/v0.262.0...v0.263.0) (2026-12-12)


### Features

* **board:** offer remote dialog answer in owner floor alerts ([#2346](https://github.com/avivsinai/agent-message-queue/issues/2346)) ([6d444ff](https://github.com/avivsinai/agent-message-queue/commit/6d444ff4515656ede66e06cced2316698f946c8f))
* **build:** catch unsafe array expansion and mixed JSON streams before handoff ([#2351](https://github.com/avivsinai/agent-message-queue/issues/2351)) ([73ce219](https://github.com/avivsinai/agent-message-queue/commit/73ce21950b4ddf0cb4fe8c08ad8ec3195a63232e))
* **pi:** emit advisory prompt_id for non-terminal actionGate Buzz dialogs ([#2356](https://github.com/avivsinai/agent-message-queue/issues/2356)) ([40ef840](https://github.com/avivsinai/agent-message-queue/commit/40ef840de6cd9e387842ea952abb87ef363d8663))


### Bug Fixes

* **board:** confirm PR head before readiness notice ([#2354](https://github.com/avivsinai/agent-message-queue/issues/2354)) ([5da777b](https://github.com/avivsinai/agent-message-queue/commit/5da777ba24ea0b277e0f8c5584c60b21119c982c))
* **board:** retain prior AMQ review routing after a head change ([#2355](https://github.com/avivsinai/agent-message-queue/issues/2355)) ([a60290e](https://github.com/avivsinai/agent-message-queue/commit/a60290e579ad485d0497abc2691a9057797a6a4f))
* **cli:** retain live pi dialog incidents across restarts ([#2347](https://github.com/avivsinai/agent-message-queue/issues/2347)) ([7e89ce5](https://github.com/avivsinai/agent-message-queue/commit/7e89ce5125bba01f0b7ade88ea1e69153ef59678))
* **format:** compare review and landing heads as full commit ids ([#2349](https://github.com/avivsinai/agent-message-queue/issues/2349)) ([9d75ac3](https://github.com/avivsinai/agent-message-queue/commit/9d75ac38406ec681817c506a4c717267076215d8))
* **usage:** reduce peak memory when counting Pi fork usage ([#2360](https://github.com/avivsinai/agent-message-queue/issues/2360)) ([aaef4de](https://github.com/avivsinai/agent-message-queue/commit/aaef4de435f63cf734fd4bf766daa5a986f902f4))
* **usage:** stream the history index to reduce watcher memory peaks ([#2358](https://github.com/avivsinai/agent-message-queue/issues/2358)) ([3f0b474](https://github.com/avivsinai/agent-message-queue/commit/3f0b47414c4220e9f8162fcff987342c53c52ba8))

## [0.262.0](https://github.com/avivsinai/agent-message-queue/compare/v0.261.0...v0.262.0) (2026-12-12)


### Performance Improvements

* **board:** stream history publication and compact watch index memory ([#2342](https://github.com/avivsinai/agent-message-queue/issues/2342)) ([56afbc0](https://github.com/avivsinai/agent-message-queue/commit/56afbc06bdaea318932dccf6d5dc61313ec02fd5))

## [0.261.0](https://github.com/avivsinai/agent-message-queue/compare/v0.260.1...v0.261.0) (2026-12-12)


### Features

* **cli:** show request ids in owed reminders ([#2338](https://github.com/avivsinai/agent-message-queue/issues/2338)) ([a91da02](https://github.com/avivsinai/agent-message-queue/commit/a91da0256436cf853dc38c4875a298954a70688d))


### Bug Fixes

* **board:** link contributor re-review changes ([#2336](https://github.com/avivsinai/agent-message-queue/issues/2336)) ([9fdfb1f](https://github.com/avivsinai/agent-message-queue/commit/9fdfb1f318344eb5e297a5e18488b33f2021bf68))
* **board:** name missing retro repository declarations ([#2333](https://github.com/avivsinai/agent-message-queue/issues/2333)) ([a05e015](https://github.com/avivsinai/agent-message-queue/commit/a05e0150ad69f8c078ac8f0111a62c3923a017fe))

## [0.260.1](https://github.com/avivsinai/agent-message-queue/compare/v0.260.0...v0.260.1) (2026-12-12)


### Bug Fixes

* **board:** do not report board_stale on a floor notification read timeout ([#2309](https://github.com/avivsinai/agent-message-queue/issues/2309)) ([297a669](https://github.com/avivsinai/agent-message-queue/commit/297a669be7461327dfe8bb00e6e9976e330efad4))
* **board:** keep project paths out of bead actions ([#2317](https://github.com/avivsinai/agent-message-queue/issues/2317)) ([0f6b895](https://github.com/avivsinai/agent-message-queue/commit/0f6b895aff6dd0d4833236fa4d97d74a897db43e))

## [0.260.0](https://github.com/avivsinai/agent-message-queue/compare/v0.259.0...v0.260.0) (2026-12-12)


### Features

* **gate:** approve a one-way action once in Claude Code ([#2210](https://github.com/avivsinai/agent-message-queue/issues/2210)) ([a4ceb92](https://github.com/avivsinai/agent-message-queue/commit/a4ceb925113202826c2abb7b183d74e9d715fa9d))


### Bug Fixes

* **board:** fail closed when working directory conflicts with pinned base root ([#2329](https://github.com/avivsinai/agent-message-queue/issues/2329)) ([3ef3f6b](https://github.com/avivsinai/agent-message-queue/commit/3ef3f6b868089c236c8a8fd835b6a521615e3d33))
* **board:** honor terminal PR state and AMQ approval ([#2327](https://github.com/avivsinai/agent-message-queue/issues/2327)) ([fbc3953](https://github.com/avivsinai/agent-message-queue/commit/fbc3953a91a5a31cccba9db3adfc834fbd5c6685))
* **board:** retire unconfigured beads namespaces on complete reconciliation ([#2326](https://github.com/avivsinai/agent-message-queue/issues/2326)) ([640bfe1](https://github.com/avivsinai/agent-message-queue/commit/640bfe105f5048b99638d2523f1ae5ca7015a7f6))
* **cli:** require owner proof for every write as the owner ([#2313](https://github.com/avivsinai/agent-message-queue/issues/2313)) ([a9405db](https://github.com/avivsinai/agent-message-queue/commit/a9405db3451cb6d6a2d6399d1046ee13f80ca43a))
* **wake:** let retirement wait for lifecycle transitions ([#2324](https://github.com/avivsinai/agent-message-queue/issues/2324)) ([abf1d51](https://github.com/avivsinai/agent-message-queue/commit/abf1d515d6d8b6372b0f8ead2bf31b9f0f2d9c19))

## [0.259.0](https://github.com/avivsinai/agent-message-queue/compare/v0.258.0...v0.259.0) (2026-12-12)


### Features

* **board:** alert lead on repeated review rounds ([#2310](https://github.com/avivsinai/agent-message-queue/issues/2310)) ([68d8fa2](https://github.com/avivsinai/agent-message-queue/commit/68d8fa20775e3816f3e839b106af9d238151a2a1))


### Bug Fixes

* **board:** publish fixed reasons instead of raw errors ([#2314](https://github.com/avivsinai/agent-message-queue/issues/2314)) ([6f45689](https://github.com/avivsinai/agent-message-queue/commit/6f456893812ae14b92c482d457dcbf43469e524f))
* **cli:** wait for a new Pi seat before its first wake ([#2316](https://github.com/avivsinai/agent-message-queue/issues/2316)) ([cf5578d](https://github.com/avivsinai/agent-message-queue/commit/cf5578ddbbe79b0331724b00d9760f733c1dde9f))
* **remote:** look up an unconfirmed Buzz reply before telling the agent ([6187cf4](https://github.com/avivsinai/agent-message-queue/commit/6187cf4407c0a21582f82df27214798ca10b6fb7))


### Performance Improvements

* **board:** buffer HTML template output ([#2312](https://github.com/avivsinai/agent-message-queue/issues/2312)) ([84f1a35](https://github.com/avivsinai/agent-message-queue/commit/84f1a35d7e03aa04a0cfbb11e88bb39d878e8ce5))
* **board:** keep live watch memory under 60 MiB steady and 100 MiB peak ([#2318](https://github.com/avivsinai/agent-message-queue/issues/2318)) ([827f75c](https://github.com/avivsinai/agent-message-queue/commit/827f75c05f18fc9cdb9c5828df10713f9f5ae0fe))

## [0.258.0](https://github.com/avivsinai/agent-message-queue/compare/v0.257.0...v0.258.0) (2026-12-12)


### Features

* **board:** settle merged PR review requests without third-party authority ([#2300](https://github.com/avivsinai/agent-message-queue/issues/2300)) ([b7c6388](https://github.com/avivsinai/agent-message-queue/commit/b7c6388ecae2cef46eb683e03db84eb8bfdab5ca))
* **dispatch:** support typed review transfers ([#2297](https://github.com/avivsinai/agent-message-queue/issues/2297)) ([ee83877](https://github.com/avivsinai/agent-message-queue/commit/ee8387723db7e91ede6b256a8a65a03c03192fcf))


### Bug Fixes

* **board:** stop alerts for withdrawn pull requests ([#2299](https://github.com/avivsinai/agent-message-queue/issues/2299)) ([2e28917](https://github.com/avivsinai/agent-message-queue/commit/2e28917658b605a6c75da620a305948b845d0bff))


### Performance Improvements

* **workspace:** cut worktree audit git fan-out for the board ([#2295](https://github.com/avivsinai/agent-message-queue/issues/2295)) ([6eaae94](https://github.com/avivsinai/agent-message-queue/commit/6eaae94c41c060f4da58fb3e1cf1b3707546d348))

## [0.257.0](https://github.com/avivsinai/agent-message-queue/compare/v0.256.0...v0.257.0) (2026-12-12)


### Bug Fixes

* **board:** fetch merged-PR head checks for the retro CI join ([#2289](https://github.com/avivsinai/agent-message-queue/issues/2289)) ([477d4a1](https://github.com/avivsinai/agent-message-queue/commit/477d4a1f42ae64fea16364c32e8be57abe38264d))
* **dispatch:** explain ambiguous PR refusals ([#2292](https://github.com/avivsinai/agent-message-queue/issues/2292)) ([276aeae](https://github.com/avivsinai/agent-message-queue/commit/276aeae6b036067f0db52380a1f5592ca08d4b76))


### Performance Improvements

* **board:** avoid duplicate task and message data during watch updates ([#2293](https://github.com/avivsinai/agent-message-queue/issues/2293)) ([5448be5](https://github.com/avivsinai/agent-message-queue/commit/5448be51efd6a56bd740775f2871b4b187ed87ff))
* **board:** incremental watch obligations, streaming history delta, and streaming retention ([#2265](https://github.com/avivsinai/agent-message-queue/issues/2265)) ([b78fd5b](https://github.com/avivsinai/agent-message-queue/commit/b78fd5bac3df1cc7238bd949367f71b31bed8311))

## [0.256.0](https://github.com/avivsinai/agent-message-queue/compare/v0.255.0...v0.256.0) (2026-12-12)


### Features

* **build:** add pre-handoff verification command ([#2287](https://github.com/avivsinai/agent-message-queue/issues/2287)) ([68c3d8c](https://github.com/avivsinai/agent-message-queue/commit/68c3d8c70a1c7c5c485ae456b7c5c3c060c975f6))
* **cli:** select handoff reviewers from the configured pool ([#2284](https://github.com/avivsinai/agent-message-queue/issues/2284)) ([5b7b41a](https://github.com/avivsinai/agent-message-queue/commit/5b7b41a46e354054af8a929c11a260bc78b9b04b))
* **dispatch:** record delivered and reviewed events on land ([#2286](https://github.com/avivsinai/agent-message-queue/issues/2286)) ([5395b43](https://github.com/avivsinai/agent-message-queue/commit/5395b43201e0aa469d79329c59fc235ed64b4c9c))
* **retro:** report CI and review outcomes per delivery ([#2280](https://github.com/avivsinai/agent-message-queue/issues/2280)) ([b8575f5](https://github.com/avivsinai/agent-message-queue/commit/b8575f548d4c94ac1030fb742faf15d42d4f6ed2))


### Bug Fixes

* **board:** keep dialog recovery reminders active ([#2276](https://github.com/avivsinai/agent-message-queue/issues/2276)) ([40f270e](https://github.com/avivsinai/agent-message-queue/commit/40f270eb85bc58626ae526c693746139f21d15a3))
* **board:** keep exact worktree paths in cleanup commands ([#2278](https://github.com/avivsinai/agent-message-queue/issues/2278)) ([eb6c558](https://github.com/avivsinai/agent-message-queue/commit/eb6c5581a62ce02ae249f4911d3955053d542a2a))
* **board:** report errors joined with cancellation ([#2279](https://github.com/avivsinai/agent-message-queue/issues/2279)) ([6380066](https://github.com/avivsinai/agent-message-queue/commit/6380066f830fd5e4f133314f8eda58b91b014e54))
* **board:** request re-review after AMQ-reviewed heads change ([#2275](https://github.com/avivsinai/agent-message-queue/issues/2275)) ([b700058](https://github.com/avivsinai/agent-message-queue/commit/b70005820cd743b02c172b2f8ae0220116c932a6))
* **board:** surface history errors after deadlines ([#2277](https://github.com/avivsinai/agent-message-queue/issues/2277)) ([c09dc58](https://github.com/avivsinai/agent-message-queue/commit/c09dc581b318af61d21e4a87350151cdd0329000))
* **dispatch:** include card links in builder assignments ([#2283](https://github.com/avivsinai/agent-message-queue/issues/2283)) ([741a49d](https://github.com/avivsinai/agent-message-queue/commit/741a49d2607e626fa375288cffd90523b84e7d87))
* **remote:** log an unconfirmed Buzz reply and tell the agent ([effcbd1](https://github.com/avivsinai/agent-message-queue/commit/effcbd167ebc9842b6d14a1f26a0d2d97b694743))
* **usage:** make history scans converge under an expiring deadline ([#2282](https://github.com/avivsinai/agent-message-queue/issues/2282)) ([7d54caa](https://github.com/avivsinai/agent-message-queue/commit/7d54caa8cd0786dbb989db509aa89fc8572660b5))

## [0.255.0](https://github.com/avivsinai/agent-message-queue/compare/v0.254.0...v0.255.0) (2026-12-11)


### Features

* **board:** alert the owner when seat wakes die ([#2258](https://github.com/avivsinai/agent-message-queue/issues/2258)) ([d436ce3](https://github.com/avivsinai/agent-message-queue/commit/d436ce31723f4540c43a270d4a7b7a484a6b26f8))
* **board:** ask the team lead to remove a coder ([#2213](https://github.com/avivsinai/agent-message-queue/issues/2213)) ([6beeee5](https://github.com/avivsinai/agent-message-queue/commit/6beeee5f5fca962b5dee932e7367fe1b4cc42528))
* **board:** let the owner judge sampled review findings from the Inbox ([#2168](https://github.com/avivsinai/agent-message-queue/issues/2168)) ([cc5f7ea](https://github.com/avivsinai/agent-message-queue/commit/cc5f7eae151b4e2e06418037b3c75a47b494e467))
* **board:** replace newer snapshots in place ([#2268](https://github.com/avivsinai/agent-message-queue/issues/2268)) ([53b1bdf](https://github.com/avivsinai/agent-message-queue/commit/53b1bdf9a42d0b4c181a1bdf1055e744d7342a6d))
* **cli:** preview and settle all owner withdrawals ([#2270](https://github.com/avivsinai/agent-message-queue/issues/2270)) ([2ed9a73](https://github.com/avivsinai/agent-message-queue/commit/2ed9a73050879ef7f8eb3ac18bb7764c54ebbdf3))
* **cli:** verify owner answers delivered to the recipient ([#2249](https://github.com/avivsinai/agent-message-queue/issues/2249)) ([a02c641](https://github.com/avivsinai/agent-message-queue/commit/a02c64116454e3375af04f813767a6e7f924d648))
* **launch:** stop idle pi seats through the bridge ([#2253](https://github.com/avivsinai/agent-message-queue/issues/2253)) ([9825c81](https://github.com/avivsinai/agent-message-queue/commit/9825c81f03ceb47431fe5bb3638c1044f5cb7b26))
* **zap:** add the amq-zap worktree export/import companion ([#2234](https://github.com/avivsinai/agent-message-queue/issues/2234)) ([52e3208](https://github.com/avivsinai/agent-message-queue/commit/52e3208e0a90924476cd081b6fcbaf73c3509d80))


### Bug Fixes

* **board:** keep Codex and Claude homes, account homes and raw source text out of public faces ([#2247](https://github.com/avivsinai/agent-message-queue/issues/2247)) ([0c5eb79](https://github.com/avivsinai/agent-message-queue/commit/0c5eb7906a7ff5c37f61c736ee2b9abfba877fa4))
* **board:** key model history tasks by session ([#2197](https://github.com/avivsinai/agent-message-queue/issues/2197)) ([02a0882](https://github.com/avivsinai/agent-message-queue/commit/02a0882f000fca738bbf403e0e3b6a735993d3c3))
* **board:** name the tracker schema recovery procedure ([#2272](https://github.com/avivsinai/agent-message-queue/issues/2272)) ([a0934d2](https://github.com/avivsinai/agent-message-queue/commit/a0934d295ef4fe0768da0415f33030835bbf9a72))
* **board:** name unresolved PR bead trailers ([#2250](https://github.com/avivsinai/agent-message-queue/issues/2250)) ([b478ab0](https://github.com/avivsinai/agent-message-queue/commit/b478ab0832cf124e9a5c79eff99b896b5d0ca5e7))
* **board:** publish opaque Claude task-list references in every gap and error ([#2245](https://github.com/avivsinai/agent-message-queue/issues/2245)) ([397696b](https://github.com/avivsinai/agent-message-queue/commit/397696b56822d81d40998a2c6037a4384128998b))
* **board:** recognize attributed exact-head reviews on shared-login PRs ([#2266](https://github.com/avivsinai/agent-message-queue/issues/2266)) ([74940bd](https://github.com/avivsinai/agent-message-queue/commit/74940bd1d74be34c1bfecb701a752e5f4b91d689))
* **board:** require one distinct bead for silence suppression ([#2267](https://github.com/avivsinai/agent-message-queue/issues/2267)) ([843cde8](https://github.com/avivsinai/agent-message-queue/commit/843cde8c151361000fc9515fa29908006cb15abf))
* **board:** stop minute-scale watcher fallback ([#2269](https://github.com/avivsinai/agent-message-queue/issues/2269)) ([a805397](https://github.com/avivsinai/agent-message-queue/commit/a80539796a1643da503eb73e7f7886a368711c82))
* **board:** stop silence nudges for requests whose mentioned bead closed ([#2259](https://github.com/avivsinai/agent-message-queue/issues/2259)) ([f15bd86](https://github.com/avivsinai/agent-message-queue/commit/f15bd869fa395edbed74195d735cd46e7d180edd))
* **board:** suppress silence notices for blocked requests ([#2254](https://github.com/avivsinai/agent-message-queue/issues/2254)) ([b58fa2e](https://github.com/avivsinai/agent-message-queue/commit/b58fa2ef4a3160165ff134deee7635e5ba7b67da))
* **bridge:** dial the record up reads, tick only while records exist ([#2239](https://github.com/avivsinai/agent-message-queue/issues/2239)) ([4ff10e1](https://github.com/avivsinai/agent-message-queue/commit/4ff10e1da1528afa9737e3a82e2c678b5dd4bcae))
* **bridge:** pair reruns, foreground dial child, and exit-code passthrough ([#2238](https://github.com/avivsinai/agent-message-queue/issues/2238)) ([eecd185](https://github.com/avivsinai/agent-message-queue/commit/eecd185f60013e959075e8bcabc757f2106f3498))
* **release:** confirm skill publish responses ([#2271](https://github.com/avivsinai/agent-message-queue/issues/2271)) ([d04d148](https://github.com/avivsinai/agent-message-queue/commit/d04d148edabb1a47063f7c6e395b8dcacd6f95e2))
* **release:** handle cached skill verification misses ([#2260](https://github.com/avivsinai/agent-message-queue/issues/2260)) ([346c5b5](https://github.com/avivsinai/agent-message-queue/commit/346c5b53cbae779261ebcd566f662e547c93e174))
* **thread:** read message headers concurrently in CollectAll ([#2261](https://github.com/avivsinai/agent-message-queue/issues/2261)) ([c4d934d](https://github.com/avivsinai/agent-message-queue/commit/c4d934d7d50e229f7b0e12de004f446008625c4c))
* **zap:** refuse writes outside repository and close import gaps ([#2262](https://github.com/avivsinai/agent-message-queue/issues/2262)) ([edf2ed2](https://github.com/avivsinai/agent-message-queue/commit/edf2ed249b0ddb6b46690696c1bf095d13b7cb09))


### Performance Improvements

* **board:** bound memory used to publish watch updates ([#2251](https://github.com/avivsinai/agent-message-queue/issues/2251)) ([fc3be95](https://github.com/avivsinai/agent-message-queue/commit/fc3be9538b6a268c7c4ab6a116cb6dd4b99b59a8))
* **board:** cut watch projection, digest, and history allocs ([#2252](https://github.com/avivsinai/agent-message-queue/issues/2252)) ([791bc03](https://github.com/avivsinai/agent-message-queue/commit/791bc039b9a4414498dc14b89748fa47364bdf39))

## [0.254.0](https://github.com/avivsinai/agent-message-queue/compare/v0.253.0...v0.254.0) (2026-12-11)


### Features

* **board:** show standing order audiences ([#2232](https://github.com/avivsinai/agent-message-queue/issues/2232)) ([c77f867](https://github.com/avivsinai/agent-message-queue/commit/c77f867a6f3565426283f78d673a641bef063888))
* **bridge:** add bounded command dial exchanges ([#2203](https://github.com/avivsinai/agent-message-queue/issues/2203)) ([74879ca](https://github.com/avivsinai/agent-message-queue/commit/74879ca125076cbda8a654f340f263fe4c8649b9))
* **bridge:** dial configured peers during up ([#2221](https://github.com/avivsinai/agent-message-queue/issues/2221)) ([b9d87a6](https://github.com/avivsinai/agent-message-queue/commit/b9d87a680c118530b3a9ba950d1b1050576312be))
* **bridge:** pair both hosts over dial ([#2223](https://github.com/avivsinai/agent-message-queue/issues/2223)) ([0fda2e0](https://github.com/avivsinai/agent-message-queue/commit/0fda2e0e52450bea47788c6c032ee9318125fdb5))
* **cli:** send and reply across pinned bridge hosts ([#2218](https://github.com/avivsinai/agent-message-queue/issues/2218)) ([8f1cd46](https://github.com/avivsinai/agent-message-queue/commit/8f1cd46a0c5f6dd09d4e5435202f78c8769925af))
* **launch:** adopt previous-boot pi conversations ([#2230](https://github.com/avivsinai/agent-message-queue/issues/2230)) ([ecb1056](https://github.com/avivsinai/agent-message-queue/commit/ecb1056430f17f55ea5e16772ecde5411fcf2575))


### Bug Fixes

* **board:** expose older unresolved obligations ([#2229](https://github.com/avivsinai/agent-message-queue/issues/2229)) ([ec57e49](https://github.com/avivsinai/agent-message-queue/commit/ec57e49a54e943896fd8ab144d8bde65183ff094))
* **board:** keep queue roots, local paths and native ids out of every public board face ([#2236](https://github.com/avivsinai/agent-message-queue/issues/2236)) ([f81b0df](https://github.com/avivsinai/agent-message-queue/commit/f81b0df616a796dc4ac0865ae4966709f2611737))
* **board:** pull idle working builders after ready grace ([#2222](https://github.com/avivsinai/agent-message-queue/issues/2222)) ([151a320](https://github.com/avivsinai/agent-message-queue/commit/151a3209f96fbe40ae85e2f3a1017ed452f68f2c))
* **board:** retain watches across partial AMQ reads ([#2212](https://github.com/avivsinai/agent-message-queue/issues/2212)) ([8360916](https://github.com/avivsinai/agent-message-queue/commit/83609161d0a63c3da1ba0ebc8ecad4454dd69e0f))
* **board:** route public copy commands through the project, not a queue root ([#2216](https://github.com/avivsinai/agent-message-queue/issues/2216)) ([ccec5f3](https://github.com/avivsinai/agent-message-queue/commit/ccec5f38ab958fc4b64dfebcb029c016a0906533))
* **board:** show opaque references for native task containers ([#2137](https://github.com/avivsinai/agent-message-queue/issues/2137)) ([1a317d3](https://github.com/avivsinai/agent-message-queue/commit/1a317d3abc1d9641263eb10783d772a1482d0dc5))
* **bridge:** stop idle refresh checks after cancellation ([#2237](https://github.com/avivsinai/agent-message-queue/issues/2237)) ([a75b0fd](https://github.com/avivsinai/agent-message-queue/commit/a75b0fd02ea9d9ed9ed1a96368e376b2d0e99709))
* **cli:** the printed completion recipe wakes the requester ([#2219](https://github.com/avivsinai/agent-message-queue/issues/2219)) ([0c36ee4](https://github.com/avivsinai/agent-message-queue/commit/0c36ee4e7e032836900ad5f4686d015daa69d322))
* **dispatch:** bind finish to current assignment ([#2231](https://github.com/avivsinai/agent-message-queue/issues/2231)) ([2412fe7](https://github.com/avivsinai/agent-message-queue/commit/2412fe7a461965b6a83e84d7b7f437fb41b865cd))
* **dispatch:** guard tracker assignment generation ([#2224](https://github.com/avivsinai/agent-message-queue/issues/2224)) ([7856392](https://github.com/avivsinai/agent-message-queue/commit/7856392c7da6c9b4e75ec261c57c125f3d7a84b7))
* **remote:** keep a session's mirror mode when its binding ends ([dfa0c2e](https://github.com/avivsinai/agent-message-queue/commit/dfa0c2e0755f140700a36edc135c1ed11c0b15fe))


### Performance Improvements

* **board:** replay non-empty journals directly into Snapshot ([#2226](https://github.com/avivsinai/agent-message-queue/issues/2226)) ([d03df57](https://github.com/avivsinai/agent-message-queue/commit/d03df5717968384dcb15f2366dce16f6556bd552))
* **board:** reuse decoded base without a journal ([#2207](https://github.com/avivsinai/agent-message-queue/issues/2207)) ([b309712](https://github.com/avivsinai/agent-message-queue/commit/b309712865b21b43081579c69df17892aa591977))


### Dependencies

* bump actions/setup-node from 7.1.0 to 7.2.0 ([#2241](https://github.com/avivsinai/agent-message-queue/issues/2241)) ([8ca924a](https://github.com/avivsinai/agent-message-queue/commit/8ca924a863c04a9daf46bebabdf543228df221c1))
* bump golang.org/x/sys from 0.50.0 to 0.51.0 ([#2242](https://github.com/avivsinai/agent-message-queue/issues/2242)) ([10bb84f](https://github.com/avivsinai/agent-message-queue/commit/10bb84f22195a920a6c16c2ab90b10bf71bbeba8))

## [0.253.0](https://github.com/avivsinai/agent-message-queue/compare/v0.252.0...v0.253.0) (2026-12-10)


### Features

* **board:** bind agy conversations and read native model observations ([#2194](https://github.com/avivsinai/agent-message-queue/issues/2194)) ([589d386](https://github.com/avivsinai/agent-message-queue/commit/589d3868d9e8a8fa2d0782ae712f85dc48fca671))
* **board:** expose native model observations ([#2195](https://github.com/avivsinai/agent-message-queue/issues/2195)) ([dacb212](https://github.com/avivsinai/agent-message-queue/commit/dacb2126f9b26eaccbffe53cbc3db68022ba1d53))
* **board:** read managed launch model declarations ([#2209](https://github.com/avivsinai/agent-message-queue/issues/2209)) ([4e6ec1f](https://github.com/avivsinai/agent-message-queue/commit/4e6ec1f15a1a48444119a8aee03c6f9258be8e6d))
* **board:** verify an approved template change against a fixed window ([#2191](https://github.com/avivsinai/agent-message-queue/issues/2191)) ([eb5a3f8](https://github.com/avivsinai/agent-message-queue/commit/eb5a3f85fabf6e6b894b6f2f4d57b1abbc7c73ea))
* **remote:** add a people mirror mode that posts only person-started turns ([#2193](https://github.com/avivsinai/agent-message-queue/issues/2193)) ([8c43dff](https://github.com/avivsinai/agent-message-queue/commit/8c43dff505e22c558b41dfd0b64346e2f7f86614))
* **wake:** re-ring an undrained Pi doorbell once ([#2200](https://github.com/avivsinai/agent-message-queue/issues/2200)) ([b69ad15](https://github.com/avivsinai/agent-message-queue/commit/b69ad15e2b69c7c539579c32c1816ade36f0cf75))


### Bug Fixes

* **board:** parallelize worktree audits and avoid redundant dispatch evidence scans ([#2188](https://github.com/avivsinai/agent-message-queue/issues/2188)) ([a6a182f](https://github.com/avivsinai/agent-message-queue/commit/a6a182fba90dba25cecc902565ba978187409bbb))
* **board:** preserve complete model observations ([#2192](https://github.com/avivsinai/agent-message-queue/issues/2192)) ([7de023b](https://github.com/avivsinai/agent-message-queue/commit/7de023baf35d61f18d5ed4164fad211aec21a447))
* **launch:** reject duplicate keys in the project launch config ([#2198](https://github.com/avivsinai/agent-message-queue/issues/2198)) ([6993a6c](https://github.com/avivsinai/agent-message-queue/commit/6993a6c26a66834a66427ee8fa0f2753776b0f88))
* **release:** select current skill recovery tooling ([#2185](https://github.com/avivsinai/agent-message-queue/issues/2185)) ([6cd179d](https://github.com/avivsinai/agent-message-queue/commit/6cd179d77a2f7a97620aad809fcd9846ddafa2b2))
* **release:** validate skill recovery tags early ([#2187](https://github.com/avivsinai/agent-message-queue/issues/2187)) ([7d9dc77](https://github.com/avivsinai/agent-message-queue/commit/7d9dc7775e9287ae1d57512add3523043329d5e4))
* **remote:** close an open code fence when a mirror post is cut ([e6a884c](https://github.com/avivsinai/agent-message-queue/commit/e6a884c3a03ee28ccd3098368388cab5cccca417))
* **remote:** cut oversized replies instead of refusing them ([e6a884c](https://github.com/avivsinai/agent-message-queue/commit/e6a884c3a03ee28ccd3098368388cab5cccca417))
* **remote:** drop textual mentions from replies posted to Buzz ([e6a884c](https://github.com/avivsinai/agent-message-queue/commit/e6a884c3a03ee28ccd3098368388cab5cccca417))
* **remote:** keep a turn's answer when it sent only a status reply ([e6a884c](https://github.com/avivsinai/agent-message-queue/commit/e6a884c3a03ee28ccd3098368388cab5cccca417))
* **remote:** report machine agent claim-read and status-post failures ([#2174](https://github.com/avivsinai/agent-message-queue/issues/2174)) ([a1df177](https://github.com/avivsinai/agent-message-queue/commit/a1df1779015d49866698c0a63bac1ea51b1c0f9e))
* **usage:** read transcripts through a symlinked home ([#2190](https://github.com/avivsinai/agent-message-queue/issues/2190)) ([abdbd93](https://github.com/avivsinai/agent-message-queue/commit/abdbd938b0d8340cfb4d41f5b60595f3e53e5885))


### Performance Improvements

* **board:** read full JSON within its deadline ([#2189](https://github.com/avivsinai/agent-message-queue/issues/2189)) ([54baa3d](https://github.com/avivsinai/agent-message-queue/commit/54baa3d631bec94a90036376547a8221caae3f82))
* **cli:** cache turn advice message headers ([#2208](https://github.com/avivsinai/agent-message-queue/issues/2208)) ([f5bb58b](https://github.com/avivsinai/agent-message-queue/commit/f5bb58be9aeb5635a0d572afc8ef23191e941805))

## [0.252.0](https://github.com/avivsinai/agent-message-queue/compare/v0.251.0...v0.252.0) (2026-12-10)


### Features

* **board:** show release gaps on Status ([#2179](https://github.com/avivsinai/agent-message-queue/issues/2179)) ([c64739f](https://github.com/avivsinai/agent-message-queue/commit/c64739ff4e88c191e1eec22d09a24313754051e2))
* **dispatch:** require different review models when configured ([#2184](https://github.com/avivsinai/agent-message-queue/issues/2184)) ([d93de09](https://github.com/avivsinai/agent-message-queue/commit/d93de09c5ed6579c62b753cffc69a9a6fd3e9baf))


### Bug Fixes

* **board:** group dormant seat alerts ([#2182](https://github.com/avivsinai/agent-message-queue/issues/2182)) ([cf7a1a9](https://github.com/avivsinai/agent-message-queue/commit/cf7a1a923673568190d3b4de3afb90c2d90754f3))
* **board:** keep 'unknown time' when a snapshot has no publication time ([#2180](https://github.com/avivsinai/agent-message-queue/issues/2180)) ([7e56bac](https://github.com/avivsinai/agent-message-queue/commit/7e56bacfd516ee6531ab137138ebc3b8404478fb))
* **board:** read session close previews concurrently ([#2172](https://github.com/avivsinai/agent-message-queue/issues/2172)) ([4296729](https://github.com/avivsinai/agent-message-queue/commit/42967296cfad22d93cb260a251029a1bea31276d))
* **release:** publish skills under their configured canonical names ([#2178](https://github.com/avivsinai/agent-message-queue/issues/2178)) ([041261a](https://github.com/avivsinai/agent-message-queue/commit/041261a8f9b194390d10496685542fb3a62857b4))

## [0.251.0](https://github.com/avivsinai/agent-message-queue/compare/v0.250.0...v0.251.0) (2026-12-10)


### Features

* **board:** alert the lead when a merged PR leaves its bead in progress ([#2170](https://github.com/avivsinai/agent-message-queue/issues/2170)) ([6157f3d](https://github.com/avivsinai/agent-message-queue/commit/6157f3d99444acfb9142e2b0cc8951d8e7169b4c))
* **board:** show coders and models, and ask the lead to change a coder's model ([#2167](https://github.com/avivsinai/agent-message-queue/issues/2167)) ([7590bea](https://github.com/avivsinai/agent-message-queue/commit/7590bea87a8d786e93355af1781e0f9a5f032465))


### Bug Fixes

* **board:** do not pull work for coordination roles ([#2171](https://github.com/avivsinai/agent-message-queue/issues/2171)) ([09daa98](https://github.com/avivsinai/agent-message-queue/commit/09daa98104285554866c8d07120bb8e01c08ae3c))
* **board:** keep near-cap notices through the account reset ([#2164](https://github.com/avivsinai/agent-message-queue/issues/2164)) ([441b29c](https://github.com/avivsinai/agent-message-queue/commit/441b29c2b0b44a6daf63edbffe2866283118e757))
* **board:** measure model quality on settled tasks only ([#2158](https://github.com/avivsinai/agent-message-queue/issues/2158)) ([f4ad21a](https://github.com/avivsinai/agent-message-queue/commit/f4ad21ac86a6240879aff7ba5fafa10ee73a588e))
* **board:** preserve live queue read failures ([#2173](https://github.com/avivsinai/agent-message-queue/issues/2173)) ([dc00217](https://github.com/avivsinai/agent-message-queue/commit/dc002173288f579576f4eb8e1ffedce3205d149b))
* **dispatch:** ignore closed foreign requests ([#2165](https://github.com/avivsinai/agent-message-queue/issues/2165)) ([6db45ba](https://github.com/avivsinai/agent-message-queue/commit/6db45ba195bf37a2c79e158a4c509508ff781200))
* **wake:** show the last doorbell update in stalled-seat notices ([#2175](https://github.com/avivsinai/agent-message-queue/issues/2175)) ([39a2381](https://github.com/avivsinai/agent-message-queue/commit/39a23814aa955d5903bd4244c1970299c661acc2))

## [0.250.0](https://github.com/avivsinai/agent-message-queue/compare/v0.249.0...v0.250.0) (2026-12-10)


### Features

* **board:** add a Status view of problems and team activity ([#2140](https://github.com/avivsinai/agent-message-queue/issues/2140)) ([2e64534](https://github.com/avivsinai/agent-message-queue/commit/2e64534907fa2d9832cec091fa53e301ca31ef00))
* **launch:** swap a stopped seat model ([#2114](https://github.com/avivsinai/agent-message-queue/issues/2114)) ([bf5f05a](https://github.com/avivsinai/agent-message-queue/commit/bf5f05a3dfcc41b04e0969e3012195d441403926))
* **retro:** report review verdicts per reviewing seat ([#2157](https://github.com/avivsinai/agent-message-queue/issues/2157)) ([c3bcaab](https://github.com/avivsinai/agent-message-queue/commit/c3bcaabf6b7e2bcf191d2be992b8ec291fe2d441))
* **skills:** add a model quality tuner skill ([#2146](https://github.com/avivsinai/agent-message-queue/issues/2146)) ([ce9461c](https://github.com/avivsinai/agent-message-queue/commit/ce9461c4bae784259a3d2060dc03fe439842f38a))
* **wake:** steer urgent mail to busy pi seats ([#2110](https://github.com/avivsinai/agent-message-queue/issues/2110)) ([a73606a](https://github.com/avivsinai/agent-message-queue/commit/a73606a3b5585746b01c03dbf6b5911bef649bd3))


### Bug Fixes

* **board:** bound usage turn aggregation ([#2160](https://github.com/avivsinai/agent-message-queue/issues/2160)) ([bbdd8e0](https://github.com/avivsinai/agent-message-queue/commit/bbdd8e0afd381456193f513acf0932819ac7a62b))
* **board:** dedupe model outage floor notices ([#2154](https://github.com/avivsinai/agent-message-queue/issues/2154)) ([2e09fbe](https://github.com/avivsinai/agent-message-queue/commit/2e09fbefbb4dec0801b5a914afbb6ef6dfaf4d21))
* **board:** do not pull work for a card-holding seat ([#2161](https://github.com/avivsinai/agent-message-queue/issues/2161)) ([b48e792](https://github.com/avivsinai/agent-message-queue/commit/b48e792efcdf0fdd9b9f62aa3f7285465ad730d0))
* **board:** notify the owner after a seat waits on a prompt for 15 minutes ([#2155](https://github.com/avivsinai/agent-message-queue/issues/2155)) ([89c3efb](https://github.com/avivsinai/agent-message-queue/commit/89c3efb8685faa7b8eeef33d549f5b0fc3505df0))
* **board:** notify the owner when an affected seat receives its own alert ([#2151](https://github.com/avivsinai/agent-message-queue/issues/2151)) ([4380aa6](https://github.com/avivsinai/agent-message-queue/commit/4380aa677bdd13f09d72dd7c179d8f7859a15609))
* **board:** retry a stopped seat when its model answers a peer ([#2153](https://github.com/avivsinai/agent-message-queue/issues/2153)) ([9f1b483](https://github.com/avivsinai/agent-message-queue/commit/9f1b4834f9bedb0a81325bbfe1c9e8a5b254e550))
* **dispatch:** finish an item with its merged repair PR ([#2162](https://github.com/avivsinai/agent-message-queue/issues/2162)) ([97a8cfd](https://github.com/avivsinai/agent-message-queue/commit/97a8cfd3912cc0340545bd98d3960918c48fce5f))
* **wake:** preserve urgent steer after doorbell presentation ([#2156](https://github.com/avivsinai/agent-message-queue/issues/2156)) ([d4e103a](https://github.com/avivsinai/agent-message-queue/commit/d4e103a1392a8fd6af937a2791fab10b15925d16))

## [0.249.0](https://github.com/avivsinai/agent-message-queue/compare/v0.248.0...v0.249.0) (2026-12-10)


### Features

* **board:** add a machine-wide Usage page ([#2149](https://github.com/avivsinai/agent-message-queue/issues/2149)) ([90e76f9](https://github.com/avivsinai/agent-message-queue/commit/90e76f9e8337856c2cca21db8ab306a8e4f0e038))
* **board:** add a Team view with a message box to the team lead ([#2133](https://github.com/avivsinai/agent-message-queue/issues/2133)) ([a12f5b7](https://github.com/avivsinai/agent-message-queue/commit/a12f5b74af7af17e78d1026957fc72545beec739))
* **board:** add safe team close and reopen ([#2056](https://github.com/avivsinai/agent-message-queue/issues/2056)) ([377318d](https://github.com/avivsinai/agent-message-queue/commit/377318d329f57403d454a0cda649064b039ff3f3))
* **board:** report delivery quality by model ([#2135](https://github.com/avivsinai/agent-message-queue/issues/2135)) ([6dba362](https://github.com/avivsinai/agent-message-queue/commit/6dba362bb64b868297fb00fc4f7606bc45b226bb))
* **chat-watch:** deliver selected chat replies into AMQ inboxes ([#2131](https://github.com/avivsinai/agent-message-queue/issues/2131)) ([6b02f9e](https://github.com/avivsinai/agent-message-queue/commit/6b02f9e3248d402dfa05fdede97715f30ec47d15))
* **cli:** allow an optional summary on review findings ([#2138](https://github.com/avivsinai/agent-message-queue/issues/2138)) ([3c565b7](https://github.com/avivsinai/agent-message-queue/commit/3c565b7cae51cc7bb331938a624f70cee22c67dd))
* **retro:** ask the owner to audit sampled review findings ([#2147](https://github.com/avivsinai/agent-message-queue/issues/2147)) ([ac00602](https://github.com/avivsinai/agent-message-queue/commit/ac00602104953f4cbe9abf9e4a9d87639140403f))
* **skills:** add a model quality audit skill ([#2145](https://github.com/avivsinai/agent-message-queue/issues/2145)) ([4fa7762](https://github.com/avivsinai/agent-message-queue/commit/4fa77624c33a3aa7d5ee34a4455c59933b8acc90))


### Bug Fixes

* **board:** dedupe stale-request notices ([#2134](https://github.com/avivsinai/agent-message-queue/issues/2134)) ([f6ec19b](https://github.com/avivsinai/agent-message-queue/commit/f6ec19bc5dcd6a22ceb59cb8afccaaab7ba19ba1))
* **board:** keep native session ids out of public board output ([#2132](https://github.com/avivsinai/agent-message-queue/issues/2132)) ([e3a0cc8](https://github.com/avivsinai/agent-message-queue/commit/e3a0cc83b636aa9a1e30fc2b250121dadd842113))
* **board:** keep one unreadable team record from hiding every team ([#2143](https://github.com/avivsinai/agent-message-queue/issues/2143)) ([addfdee](https://github.com/avivsinai/agent-message-queue/commit/addfdee5b10cee058837d92375ee58a698ab8f4b))
* **board:** show request alternatives at plan limits ([#2142](https://github.com/avivsinai/agent-message-queue/issues/2142)) ([144d9a6](https://github.com/avivsinai/agent-message-queue/commit/144d9a65edee7db46c73012b9709543cfe53f775))
* **board:** use configured dispatch in idle-seat remedy ([#2136](https://github.com/avivsinai/agent-message-queue/issues/2136)) ([a34e6db](https://github.com/avivsinai/agent-message-queue/commit/a34e6db3eb1b25b49fd88532bb4554f1e030f845))
* **cli:** make stale-request remedies actionable ([#2139](https://github.com/avivsinai/agent-message-queue/issues/2139)) ([2fff6a5](https://github.com/avivsinai/agent-message-queue/commit/2fff6a5bd998b66fbde3f31e012e9448fedb0d7d))

## [0.248.0](https://github.com/avivsinai/agent-message-queue/compare/v0.247.0...v0.248.0) (2026-12-10)


### Features

* **board:** count escaped fixes per reviewing lead ([#2126](https://github.com/avivsinai/agent-message-queue/issues/2126)) ([a2674b7](https://github.com/avivsinai/agent-message-queue/commit/a2674b7c6b563f40dec1b83e3d49c78a28e5e5cb))
* **instructions:** track owner instruction status ([#2125](https://github.com/avivsinai/agent-message-queue/issues/2125)) ([4dde99c](https://github.com/avivsinai/agent-message-queue/commit/4dde99c2ee50b8bf5608e73bd01cb106c717411a))
* **pi:** gate one-way tool calls ([#2107](https://github.com/avivsinai/agent-message-queue/issues/2107)) ([041877e](https://github.com/avivsinai/agent-message-queue/commit/041877e428a1fe79646aaf6f9da2fa92a49adfab))
* **team:** keep seat model history ([#2121](https://github.com/avivsinai/agent-message-queue/issues/2121)) ([887c965](https://github.com/avivsinai/agent-message-queue/commit/887c965035898ce0dd2a566915f43d56d38acf39))


### Bug Fixes

* **board:** show the empty Requests state only for complete history ([#2119](https://github.com/avivsinai/agent-message-queue/issues/2119)) ([9783796](https://github.com/avivsinai/agent-message-queue/commit/9783796eaad162a5d1287415bffddc5659c402ff))
* **dispatch:** check current work before claiming a fleet item ([#2122](https://github.com/avivsinai/agent-message-queue/issues/2122)) ([ab6878b](https://github.com/avivsinai/agent-message-queue/commit/ab6878bd8fefbf291bca4a1cd9652d4dc20f1323))
* **handoff:** warn when a reviewer has no active seat ([#2124](https://github.com/avivsinai/agent-message-queue/issues/2124)) ([8b6ad50](https://github.com/avivsinai/agent-message-queue/commit/8b6ad50ef8c5e409fccd3c54c6e40c1afe3c84b8))
* **worktree:** refuse replacement checkout identities ([#2128](https://github.com/avivsinai/agent-message-queue/issues/2128)) ([ec95de8](https://github.com/avivsinai/agent-message-queue/commit/ec95de86b95137360c6ea4a3ca1312345466cafd))
* **worktree:** verify shared checkout after fast-forward ([#2129](https://github.com/avivsinai/agent-message-queue/issues/2129)) ([3679828](https://github.com/avivsinai/agent-message-queue/commit/3679828b527255f4e07787f78a77d97fe90a7751))

## [0.247.0](https://github.com/avivsinai/agent-message-queue/compare/v0.246.0...v0.247.0) (2026-12-10)


### Features

* **board:** assign and verify retro fixes ([#2117](https://github.com/avivsinai/agent-message-queue/issues/2117)) ([a312bf0](https://github.com/avivsinai/agent-message-queue/commit/a312bf05ce388fd94188cd903ecdd8b9e193d818))
* **cli:** validate task quality events ([#2106](https://github.com/avivsinai/agent-message-queue/issues/2106)) ([035cd50](https://github.com/avivsinai/agent-message-queue/commit/035cd50cf4474f962ab333d960e60de3c1c8063e))
* **dispatch:** let idle seats claim ready fleet work ([#2118](https://github.com/avivsinai/agent-message-queue/issues/2118)) ([1e47e80](https://github.com/avivsinai/agent-message-queue/commit/1e47e80f6422dd51332e9877dcbc5b12d93fdd5b))
* **gate:** protect one-way tool actions ([#2103](https://github.com/avivsinai/agent-message-queue/issues/2103)) ([ec41768](https://github.com/avivsinai/agent-message-queue/commit/ec417684c719f37120a13fbba1fa849f6448d56c))
* **instructions:** add owner record lookup ([#2108](https://github.com/avivsinai/agent-message-queue/issues/2108)) ([dbcf021](https://github.com/avivsinai/agent-message-queue/commit/dbcf021176b84ccbc2193edf78c7ea7acef675d3))


### Bug Fixes

* **board:** stop silence notices for closed dispatch cards ([#2115](https://github.com/avivsinai/agent-message-queue/issues/2115)) ([6de35b7](https://github.com/avivsinai/agent-message-queue/commit/6de35b744a5e77e904a41b6563d18f559e2c372a))
* **dispatch:** refuse assignments from a different repository ([#2113](https://github.com/avivsinai/agent-message-queue/issues/2113)) ([76dae2a](https://github.com/avivsinai/agent-message-queue/commit/76dae2afeb1eb9384f0a3b52d73b88dbf915b741))
* **dispatch:** resume landing after a lost merge reply ([#2116](https://github.com/avivsinai/agent-message-queue/issues/2116)) ([fcc8b7c](https://github.com/avivsinai/agent-message-queue/commit/fcc8b7cfc279ad48a63c2ff6049b8c1e7377cd1e))

## [0.246.0](https://github.com/avivsinai/agent-message-queue/compare/v0.245.0...v0.246.0) (2026-12-09)


### Features

* **board:** retry seats after model connection errors ([#2093](https://github.com/avivsinai/agent-message-queue/issues/2093)) ([1f0efae](https://github.com/avivsinai/agent-message-queue/commit/1f0efaefdb7418749b1e2d520543a502db9d48ec))
* **launch:** adopt a running Claude conversation ([#2105](https://github.com/avivsinai/agent-message-queue/issues/2105)) ([77cb784](https://github.com/avivsinai/agent-message-queue/commit/77cb7840b043cb71a169a99a51ffa85670144b1b))
* **team:** persist committed team records ([#2095](https://github.com/avivsinai/agent-message-queue/issues/2095)) ([9c3a0c9](https://github.com/avivsinai/agent-message-queue/commit/9c3a0c95611442fed8fd0a5abdeb8bd5857777c4))
* **thread:** settle requests with resolved work ([#2088](https://github.com/avivsinai/agent-message-queue/issues/2088)) ([7f1171f](https://github.com/avivsinai/agent-message-queue/commit/7f1171f58a529c13168983053ad21304474f89f5))


### Bug Fixes

* **board:** deduplicate PR notices per head and count AMQ review responses ([#2102](https://github.com/avivsinai/agent-message-queue/issues/2102)) ([35394c2](https://github.com/avivsinai/agent-message-queue/commit/35394c2eed3a59eb77e9f25bb480f4bd98480d0e))
* **board:** shorten recurring agent notices ([#2111](https://github.com/avivsinai/agent-message-queue/issues/2111)) ([c862875](https://github.com/avivsinai/agent-message-queue/commit/c862875ba54334937f544b553ab0a9f45348af80))
* **trace:** show the searched queue when a message is missing ([#2109](https://github.com/avivsinai/agent-message-queue/issues/2109)) ([0ae9cd9](https://github.com/avivsinai/agent-message-queue/commit/0ae9cd9b4ebd972ec7f56d95ae829985904fd912))

## [0.245.0](https://github.com/avivsinai/agent-message-queue/compare/v0.244.0...v0.245.0) (2026-12-09)


### Features

* **board:** notify builders about stacked merges and closed blockers ([#2087](https://github.com/avivsinai/agent-message-queue/issues/2087)) ([ad774ff](https://github.com/avivsinai/agent-message-queue/commit/ad774ffc768b11f97ef806a386d7d5b007f60e94))


### Bug Fixes

* **dispatch:** bind retries to the displayed assignment ([#2094](https://github.com/avivsinai/agent-message-queue/issues/2094)) ([0bf6127](https://github.com/avivsinai/agent-message-queue/commit/0bf612723a089672ac796e9ee479e6610f4f54a3))
* **dispatch:** preserve finish authority across owner moves ([#2098](https://github.com/avivsinai/agent-message-queue/issues/2098)) ([0f12da8](https://github.com/avivsinai/agent-message-queue/commit/0f12da867d3708d8f70e77ffa43bb9f95a2067fc))
* **dispatch:** transfer held card on authorized move ([#2097](https://github.com/avivsinai/agent-message-queue/issues/2097)) ([4e992c3](https://github.com/avivsinai/agent-message-queue/commit/4e992c395c7149af35bf784f465a741c5695b983))

## [0.244.0](https://github.com/avivsinai/agent-message-queue/compare/v0.243.0...v0.244.0) (2026-12-09)


### Features

* **board:** compare retro windows ([#2084](https://github.com/avivsinai/agent-message-queue/issues/2084)) ([3505244](https://github.com/avivsinai/agent-message-queue/commit/3505244e3b183b6c3cc926363d603d75d9cc4c4d))
* **board:** dispatch work from Roadmap and Projects ([#2081](https://github.com/avivsinai/agent-message-queue/issues/2081)) ([8bfa0cb](https://github.com/avivsinai/agent-message-queue/commit/8bfa0cb6da19d7aef46a4df55ae567e72238acc9))
* **board:** publish local usage history ([#2079](https://github.com/avivsinai/agent-message-queue/issues/2079)) ([95c382f](https://github.com/avivsinai/agent-message-queue/commit/95c382ff886a0d9eb393e687e0c95a734a2d3fe6))
* **launch:** adopt declared native conversations ([#2067](https://github.com/avivsinai/agent-message-queue/issues/2067)) ([fcf78c4](https://github.com/avivsinai/agent-message-queue/commit/fcf78c4c40ad9208968ada9f0668d199a637b5bd))


### Bug Fixes

* **board:** tighten floor notice routing, overdue dedup, withdrawal targeting, and session scope ([#2086](https://github.com/avivsinai/agent-message-queue/issues/2086)) ([c21f0ac](https://github.com/avivsinai/agent-message-queue/commit/c21f0ac381763a7c70006e08947a23d3b8c094a0))
* **dispatch:** allow owner to move lead-assigned work with successor lineage ([#2089](https://github.com/avivsinai/agent-message-queue/issues/2089)) ([dd20c67](https://github.com/avivsinai/agent-message-queue/commit/dd20c671c4ac1d2cd3483dde8fddb33e6eac0ff1))
* **dispatch:** finish merged work when checkout sync fails ([#2085](https://github.com/avivsinai/agent-message-queue/issues/2085)) ([d2d3ae1](https://github.com/avivsinai/agent-message-queue/commit/d2d3ae1f765c297a76b26797089348ef614cbc50))
* **dispatch:** require a linked PR for third-party completion ([#2090](https://github.com/avivsinai/agent-message-queue/issues/2090)) ([48b0bec](https://github.com/avivsinai/agent-message-queue/commit/48b0becb8a5ec9b27473fe5bda14413e46a21dee))


### Performance Improvements

* **board:** read facts for all queues in one doctor call ([#2082](https://github.com/avivsinai/agent-message-queue/issues/2082)) ([82ede80](https://github.com/avivsinai/agent-message-queue/commit/82ede80a17af8f18026a13aa46f8643bcad14954))

## [0.243.0](https://github.com/avivsinai/agent-message-queue/compare/v0.242.0...v0.243.0) (2026-12-09)


### Features

* **board:** list merged clean worktrees on Floor ([#2070](https://github.com/avivsinai/agent-message-queue/issues/2070)) ([de05560](https://github.com/avivsinai/agent-message-queue/commit/de055604987e2b44008fd34af1d69fbfd2eb36bd))
* **cli:** show owed request clocks at turn boundaries ([#2077](https://github.com/avivsinai/agent-message-queue/issues/2077)) ([9b3d7e4](https://github.com/avivsinai/agent-message-queue/commit/9b3d7e436232364c2cc842071e32e91ccd8e0d51))
* **dispatch:** land a reviewed pull request and finish its item ([#2069](https://github.com/avivsinai/agent-message-queue/issues/2069)) ([6ce67e0](https://github.com/avivsinai/agent-message-queue/commit/6ce67e0a9ac221c36141d42d31e5d7651311a901))
* **launch:** retain a conversation on model-only seat replacement ([#2044](https://github.com/avivsinai/agent-message-queue/issues/2044)) ([e774d6c](https://github.com/avivsinai/agent-message-queue/commit/e774d6cf970fa4b7c5c32258c53b5cfa5a59a80d))
* **usage:** merge retained response history ([#2054](https://github.com/avivsinai/agent-message-queue/issues/2054)) ([480bfea](https://github.com/avivsinai/agent-message-queue/commit/480bfea87d3c04fe4a2e1113e7b3a512a4d5eab5))


### Bug Fixes

* **board:** scope ready-queue notices to routed seats ([#2068](https://github.com/avivsinai/agent-message-queue/issues/2068)) ([0d9b7fb](https://github.com/avivsinai/agent-message-queue/commit/0d9b7fb7b1cc34652b112b11671c9d59bd18f86e))
* **board:** summarize open requests in floor seat_model_error notices ([#2064](https://github.com/avivsinai/agent-message-queue/issues/2064)) ([bf0ca56](https://github.com/avivsinai/agent-message-queue/commit/bf0ca561ad5109ae184d35ed4c573f0ebb6600c2))
* **dispatch:** close the tracker card after an authorized finish ([#2074](https://github.com/avivsinai/agent-message-queue/issues/2074)) ([f6625a3](https://github.com/avivsinai/agent-message-queue/commit/f6625a3a98a5d1f1e7e206f3b4b3581d6c5d3d55))

## [0.242.0](https://github.com/avivsinai/agent-message-queue/compare/v0.241.0...v0.242.0) (2026-12-09)


### Features

* **board:** add source-shaped Projects view ([#2061](https://github.com/avivsinai/agent-message-queue/issues/2061)) ([04af899](https://github.com/avivsinai/agent-message-queue/commit/04af899221dc9bac46c0c861ab8e1465699cfbb1))
* **dispatch:** assign, move, and finish local work items ([#2063](https://github.com/avivsinai/agent-message-queue/issues/2063)) ([d9b67f4](https://github.com/avivsinai/agent-message-queue/commit/d9b67f4e2cf8dc2fa54f3ec1416ad03c8f4ba9ff))
* **launch:** give each seat its own worktree ([#2059](https://github.com/avivsinai/agent-message-queue/issues/2059)) ([88dd3dd](https://github.com/avivsinai/agent-message-queue/commit/88dd3dd4b4870ed0205c136e294dd0c9a786da27))
* **requests:** show deviations and link replacement requests ([#2062](https://github.com/avivsinai/agent-message-queue/issues/2062)) ([fb93bc2](https://github.com/avivsinai/agent-message-queue/commit/fb93bc21486d9e85643e5c0839407d1f3cb2d22f))
* **usage:** collect local transcript history ([#2007](https://github.com/avivsinai/agent-message-queue/issues/2007)) ([941913a](https://github.com/avivsinai/agent-message-queue/commit/941913aa2c615954f336ee95c53ff167a25ff78a))


### Bug Fixes

* **board:** defer idle notices after a service gap ([#2060](https://github.com/avivsinai/agent-message-queue/issues/2060)) ([00b1653](https://github.com/avivsinai/agent-message-queue/commit/00b1653712ca02efad787a4eb4617615507d26cb))
* **board:** report the latest check on each PR head ([#2058](https://github.com/avivsinai/agent-message-queue/issues/2058)) ([398b922](https://github.com/avivsinai/agent-message-queue/commit/398b922af8c04d96aae7c53566d6e87a6c14c8ab))

## [0.241.0](https://github.com/avivsinai/agent-message-queue/compare/v0.240.0...v0.241.0) (2026-12-09)


### Features

* **board:** complete the configured sidebar ([#2046](https://github.com/avivsinai/agent-message-queue/issues/2046)) ([e8485a0](https://github.com/avivsinai/agent-message-queue/commit/e8485a0c4b5bef9e672f132700a2a17802090309))
* **board:** read source-shaped project records ([#2051](https://github.com/avivsinai/agent-message-queue/issues/2051)) ([f5590b9](https://github.com/avivsinai/agent-message-queue/commit/f5590b95b41165c5bc772221ebf4267a406422cb))
* **thread:** let project owner withdraw stalled requests ([#2043](https://github.com/avivsinai/agent-message-queue/issues/2043)) ([27e4fc3](https://github.com/avivsinai/agent-message-queue/commit/27e4fc3bb75e58da29b12ce0fa24e5d7cbb88acd))
* **wake:** show queued pi doorbell evidence ([#2042](https://github.com/avivsinai/agent-message-queue/issues/2042)) ([a471d0c](https://github.com/avivsinai/agent-message-queue/commit/a471d0c71afa1a91a8479c2a404a37209f09e6cc))


### Bug Fixes

* **board:** prevent duplicate notices after a source read fails ([#2053](https://github.com/avivsinai/agent-message-queue/issues/2053)) ([2eb0bdb](https://github.com/avivsinai/agent-message-queue/commit/2eb0bdba54308df646011d265ece358d07b54597))
* **board:** recognize linked reviews and shared seat activity ([#2049](https://github.com/avivsinai/agent-message-queue/issues/2049)) ([481fa5d](https://github.com/avivsinai/agent-message-queue/commit/481fa5dba317d648708640af9d995cbdc5e17aac))
* **board:** show one rule above the narrow sidebar heading ([#2050](https://github.com/avivsinai/agent-message-queue/issues/2050)) ([fbe29d9](https://github.com/avivsinai/agent-message-queue/commit/fbe29d9fc4c40db3beb69f76b4fa6425f2dfe259))
* **board:** show unreleased merges without prompting for a release ([#2045](https://github.com/avivsinai/agent-message-queue/issues/2045)) ([d8bf942](https://github.com/avivsinai/agent-message-queue/commit/d8bf9425abb860b3767a8af6136be992290ff99b))
* **launch:** tolerate detached prompt helpers on idle Ghostty panes ([#2047](https://github.com/avivsinai/agent-message-queue/issues/2047)) ([30c123f](https://github.com/avivsinai/agent-message-queue/commit/30c123f3fab0293d5cb5b347dc8dea6f8db78d2b))
* **wake:** hold pi doorbell until model ready ([#2035](https://github.com/avivsinai/agent-message-queue/issues/2035)) ([cfd2ec7](https://github.com/avivsinai/agent-message-queue/commit/cfd2ec786ca530eb71ca84f73882a03bb584dc22))

## [0.240.0](https://github.com/avivsinai/agent-message-queue/compare/v0.239.0...v0.240.0) (2026-12-09)


### Features

* **board:** choose visible pages and landing view ([#2034](https://github.com/avivsinai/agent-message-queue/issues/2034)) ([7d58655](https://github.com/avivsinai/agent-message-queue/commit/7d5865541b6b8c7eca9afe4fe376af85b0a0b4c9))
* **board:** show whether reviewer routes have a notifying service ([#2037](https://github.com/avivsinai/agent-message-queue/issues/2037)) ([ec923fe](https://github.com/avivsinai/agent-message-queue/commit/ec923fe6e2fffa4175d321bd30a69ec0ce71baa2))


### Bug Fixes

* **board:** let service install verify large publications ([#2038](https://github.com/avivsinai/agent-message-queue/issues/2038)) ([8f74aed](https://github.com/avivsinai/agent-message-queue/commit/8f74aed63afad36688101637fe5b6a2a5297f82c))

## [0.239.0](https://github.com/avivsinai/agent-message-queue/compare/v0.238.0...v0.239.0) (2026-12-09)


### Features

* **board:** show latest partial handback beside bound task in Requests ([#2031](https://github.com/avivsinai/agent-message-queue/issues/2031)) ([d6a662c](https://github.com/avivsinai/agent-message-queue/commit/d6a662c1dfa85f5a0678d2ba4fa5f243526394f2))
* **board:** show outstanding assignments after a provider error ([#2032](https://github.com/avivsinai/agent-message-queue/issues/2032)) ([7cae612](https://github.com/avivsinai/agent-message-queue/commit/7cae6125247c8e753dd83d91f508b016c0b379dc))
* **launch:** add dry-run plan previews ([#2018](https://github.com/avivsinai/agent-message-queue/issues/2018)) ([e3c333d](https://github.com/avivsinai/agent-message-queue/commit/e3c333dbffe46ac53b563c344ae4f44e7e436da2))
* **launch:** resume one previous-boot session ([#2022](https://github.com/avivsinai/agent-message-queue/issues/2022)) ([511323e](https://github.com/avivsinai/agent-message-queue/commit/511323e138581aaf031b0ffae2976ef41efefc80))
* **wake:** locate the terminal pane for a waiting seat ([#2027](https://github.com/avivsinai/agent-message-queue/issues/2027)) ([8511d0d](https://github.com/avivsinai/agent-message-queue/commit/8511d0d298d40ed28f3b8e11b58dc6e860eb5243))


### Bug Fixes

* **board:** add list-price figures beside recorded pi costs ([#2029](https://github.com/avivsinai/agent-message-queue/issues/2029)) ([03d88d1](https://github.com/avivsinai/agent-message-queue/commit/03d88d17f96237fd712857af03f2ec494f76f2d9))

## [0.238.0](https://github.com/avivsinai/agent-message-queue/compare/v0.237.0...v0.238.0) (2026-12-09)


### Features

* **board:** report page service status ([#1975](https://github.com/avivsinai/agent-message-queue/issues/1975)) ([ef977bb](https://github.com/avivsinai/agent-message-queue/commit/ef977bb6a5eb9345bfa8c1b86538fca00a5a77fc))
* **board:** route contributor PR heads to a designated reviewer ([#2025](https://github.com/avivsinai/agent-message-queue/issues/2025)) ([7fd0226](https://github.com/avivsinai/agent-message-queue/commit/7fd022606bc92f23b138ca8b0122c12d6d57b67e))
* **board:** show when a Pi seat stops on a model error ([#2021](https://github.com/avivsinai/agent-message-queue/issues/2021)) ([6116a0e](https://github.com/avivsinai/agent-message-queue/commit/6116a0e98a9c93754aaded3d472dfe970502a4fd))
* **launch:** support cmux in launch seat replace and remove ([#2023](https://github.com/avivsinai/agent-message-queue/issues/2023)) ([26f10cb](https://github.com/avivsinai/agent-message-queue/commit/26f10cbc970c9d4382457e1974694ec9a8520821))
* **review:** record structured reviewer verdict on exact-commit replies ([#2026](https://github.com/avivsinai/agent-message-queue/issues/2026)) ([27e5661](https://github.com/avivsinai/agent-message-queue/commit/27e5661405190328a96e9f552bd423a8573d32d7))


### Bug Fixes

* **notificationattempt:** preserve attempt chronology ([#2024](https://github.com/avivsinai/agent-message-queue/issues/2024)) ([934bf7a](https://github.com/avivsinai/agent-message-queue/commit/934bf7a85eb8339a16a1acf42cb0351d0bb01363))

## [0.237.0](https://github.com/avivsinai/agent-message-queue/compare/v0.236.0...v0.237.0) (2026-12-09)


### Features

* **board:** add decisions view ([#2014](https://github.com/avivsinai/agent-message-queue/issues/2014)) ([b1b7e57](https://github.com/avivsinai/agent-message-queue/commit/b1b7e57db5f60596aa302cee13af64e2312217a4))
* **board:** install page login service ([#1974](https://github.com/avivsinai/agent-message-queue/issues/1974)) ([558039f](https://github.com/avivsinai/agent-message-queue/commit/558039fdaeae58da075aa0c0a206dd84c7b79d56))
* **board:** publish launch facts; old AMQ may reject role/model tickets ([d403cf9](https://github.com/avivsinai/agent-message-queue/commit/d403cf9cacab7ed1a4905489d9e2239b807a29fb))
* **board:** send owner messages to base agents ([#2006](https://github.com/avivsinai/agent-message-queue/issues/2006)) ([f6c14a1](https://github.com/avivsinai/agent-message-queue/commit/f6c14a1bd960d0083aeec4a319196d7d26366b26))
* **launch:** support Ghostty in launch seat replace and remove ([#2017](https://github.com/avivsinai/agent-message-queue/issues/2017)) ([26a27e5](https://github.com/avivsinai/agent-message-queue/commit/26a27e5b9ba981145d87f883f91866b995c48f45))
* **presence:** add opt-in seat status hooks ([#1968](https://github.com/avivsinai/agent-message-queue/issues/1968)) ([6f357ce](https://github.com/avivsinai/agent-message-queue/commit/6f357ce4828afca892e55c3e5495616aab41dd8b))

## [0.236.0](https://github.com/avivsinai/agent-message-queue/compare/v0.235.0...v0.236.0) (2026-12-09)


### Features

* **board:** add registered pages and home ([#1967](https://github.com/avivsinai/agent-message-queue/issues/1967)) ([0b73c2c](https://github.com/avivsinai/agent-message-queue/commit/0b73c2c7e7015a57b23969dc0cdc287603bda7be))
* **board:** add responsive sidebar ([#1986](https://github.com/avivsinai/agent-message-queue/issues/1986)) ([662074b](https://github.com/avivsinai/agent-message-queue/commit/662074b553ebf363e8c84cb7e254eb50043bcf15))
* **launch:** add amq launch seat replace and remove on Rex ([#2012](https://github.com/avivsinai/agent-message-queue/issues/2012)) ([4fc26b0](https://github.com/avivsinai/agent-message-queue/commit/4fc26b028f2bbb973e95c192ec910cd2b844858d))


### Bug Fixes

* **launch:** distinguish unreadable trust confirmation ([#2011](https://github.com/avivsinai/agent-message-queue/issues/2011)) ([4a61e54](https://github.com/avivsinai/agent-message-queue/commit/4a61e54bcf46ad13650dc9add0de51343e47e3e7))

## [0.235.0](https://github.com/avivsinai/agent-message-queue/compare/v0.234.0...v0.235.0) (2026-12-09)


### Features

* **board:** radar PR transitions and pending releases ([#2008](https://github.com/avivsinai/agent-message-queue/issues/2008)) ([b764732](https://github.com/avivsinai/agent-message-queue/commit/b764732d20aab30ae9ac8a1d90fef10d42789e5e))
* **board:** refine page appearance ([#1980](https://github.com/avivsinai/agent-message-queue/issues/1980)) ([e4112bb](https://github.com/avivsinai/agent-message-queue/commit/e4112bb2a35a4bdea876568304e1ad0210d5f49f))
* **cleanup:** keep pinned messages and standing orders ([#1984](https://github.com/avivsinai/agent-message-queue/issues/1984)) ([389088c](https://github.com/avivsinai/agent-message-queue/commit/389088c20f0c4034c77c89f071b2bf425d7e7a3b))
* **launch:** add amq launch seat replace for retained tmux panes ([#2002](https://github.com/avivsinai/agent-message-queue/issues/2002)) ([a5ef9c2](https://github.com/avivsinai/agent-message-queue/commit/a5ef9c2cee2a1d792c19586809e965b2b15c87be))
* **launch:** add declaration-first amq launch seat remove on tmux ([#2009](https://github.com/avivsinai/agent-message-queue/issues/2009)) ([a8f5f90](https://github.com/avivsinai/agent-message-queue/commit/a8f5f90a9ad1c987841954eaa5ba97d4913f0910))
* **launch:** add opt-in input on resume ([#1979](https://github.com/avivsinai/agent-message-queue/issues/1979)) ([a10184f](https://github.com/avivsinai/agent-message-queue/commit/a10184f1308c6d93c05d7103d453c907fbae05d6))
* **launch:** support vanished tmux panes in amq launch seat replace ([#2003](https://github.com/avivsinai/agent-message-queue/issues/2003)) ([d8e89cb](https://github.com/avivsinai/agent-message-queue/commit/d8e89cb45d5ce296db54b58c22b07156401cace0))


### Bug Fixes

* **board:** match owner replies to their direct parent ([#1988](https://github.com/avivsinai/agent-message-queue/issues/1988)) ([a9364a6](https://github.com/avivsinai/agent-message-queue/commit/a9364a6e89b7eebe562999349567c31bf67c74c2))
* **board:** prevent seat-pinned owner answers ([#1978](https://github.com/avivsinai/agent-message-queue/issues/1978)) ([85565a3](https://github.com/avivsinai/agent-message-queue/commit/85565a3c9a63b13a8792511f1866a0597b04496b))
* **board:** read pi prompts behind a live bridge ([#1999](https://github.com/avivsinai/agent-message-queue/issues/1999)) ([90cff72](https://github.com/avivsinai/agent-message-queue/commit/90cff727c249fb31ebb6a7d1f168fd57211b1501))
* **launch:** resolve close root symlinks ([#2005](https://github.com/avivsinai/agent-message-queue/issues/2005)) ([a60d12f](https://github.com/avivsinai/agent-message-queue/commit/a60d12f4ec01c97a89d43bf2926e23c2f728f5f9))

## [0.234.0](https://github.com/avivsinai/agent-message-queue/compare/v0.233.0...v0.234.0) (2026-12-09)


### Features

* **launch:** retire leftover wakes on amq launch close --stop ([#1994](https://github.com/avivsinai/agent-message-queue/issues/1994)) ([4977301](https://github.com/avivsinai/agent-message-queue/commit/4977301154501cf832f1ab2d8026f80d31e486dd))


### Bug Fixes

* **launch:** keep fresh and resume trust per session ([#1997](https://github.com/avivsinai/agent-message-queue/issues/1997)) ([d93afdd](https://github.com/avivsinai/agent-message-queue/commit/d93afdd5b14db823e14d35fd40cb7cb6b4583b69))
* **wake:** hold input during Claude compaction ([#1996](https://github.com/avivsinai/agent-message-queue/issues/1996)) ([5572a73](https://github.com/avivsinai/agent-message-queue/commit/5572a73076df6b361028cd9d82f6de39b30ef65b))

## [0.233.0](https://github.com/avivsinai/agent-message-queue/compare/v0.232.0...v0.233.0) (2026-12-08)


### Features

* **board:** detect silent seats on open work and expired bead leases ([#1987](https://github.com/avivsinai/agent-message-queue/issues/1987)) ([3f362bc](https://github.com/avivsinai/agent-message-queue/commit/3f362bc84fedaa716c2e04aa2ce2850772fe9148))
* **board:** let the owner add and withdraw standing orders ([#1992](https://github.com/avivsinai/agent-message-queue/issues/1992)) ([faf2de8](https://github.com/avivsinai/agent-message-queue/commit/faf2de8391ebc096e369ac8cec441255505cda2c))
* **launch:** reopen eligible sessions after a host reboot ([#1993](https://github.com/avivsinai/agent-message-queue/issues/1993)) ([deb7f82](https://github.com/avivsinai/agent-message-queue/commit/deb7f82239155fd3bd9ddb42f671bf9a15c7a1c5))
* **thread:** supersede review requests by task ref ([#1985](https://github.com/avivsinai/agent-message-queue/issues/1985)) ([38fb1a0](https://github.com/avivsinai/agent-message-queue/commit/38fb1a0a37a44430fb377219fbb97b6229e58eac))


### Bug Fixes

* **board:** clear overdue alerts for dismissed requests ([#1989](https://github.com/avivsinai/agent-message-queue/issues/1989)) ([f5472e4](https://github.com/avivsinai/agent-message-queue/commit/f5472e4e215cd985b9a229f07900cd4938a5470e))
* **swarm:** preserve task writes during self-refresh ([#1991](https://github.com/avivsinai/agent-message-queue/issues/1991)) ([973bcce](https://github.com/avivsinai/agent-message-queue/commit/973bcce41fdc1c31db03a837aeaf1440a6703fbb))

## [0.232.0](https://github.com/avivsinai/agent-message-queue/compare/v0.231.0...v0.232.0) (2026-12-08)


### Features

* **board:** enable idle builder backlog pull and ready-queue starvation check ([#1981](https://github.com/avivsinai/agent-message-queue/issues/1981)) ([b621a89](https://github.com/avivsinai/agent-message-queue/commit/b621a8989ed9639618e13b243bac276012a823e2))
* **launch:** add amq launch close for vacant layouts ([#1982](https://github.com/avivsinai/agent-message-queue/issues/1982)) ([73b0b69](https://github.com/avivsinai/agent-message-queue/commit/73b0b69d64573a1032e40331d6ec3a82c87ca212))


### Bug Fixes

* **board:** accept longer owner answers ([#1973](https://github.com/avivsinai/agent-message-queue/issues/1973)) ([fa0145f](https://github.com/avivsinai/agent-message-queue/commit/fa0145f5491433ca7761cfe8bbaaa0bfa3fcc1fc))
* **launch:** verify terminal ownership before closing a layout ([#1976](https://github.com/avivsinai/agent-message-queue/issues/1976)) ([565ea36](https://github.com/avivsinai/agent-message-queue/commit/565ea36371e93a4157a13acd35661b907e543d3a))
* **swarm:** deliver pending watcher events before self-refresh ([380deba](https://github.com/avivsinai/agent-message-queue/commit/380deba58e8f69c1bc16218db45702849e0c5a72))

## [0.231.0](https://github.com/avivsinai/agent-message-queue/compare/v0.230.0...v0.231.0) (2026-12-08)


### Features

* **launch:** admit pi model selection ([#1966](https://github.com/avivsinai/agent-message-queue/issues/1966)) ([b6b148c](https://github.com/avivsinai/agent-message-queue/commit/b6b148ca3070ca6cbe46e706117b9895d3711aa4))
* **remote:** report owner-edited arguments on a link call ([#1961](https://github.com/avivsinai/agent-message-queue/issues/1961)) ([b8dbd6f](https://github.com/avivsinai/agent-message-queue/commit/b8dbd6f5d6a14f0ad77e219c2ff62fa94d5d23bb))
* **remote:** timeline-event feed over amq.remote.link/1 ([#1964](https://github.com/avivsinai/agent-message-queue/issues/1964)) ([e291164](https://github.com/avivsinai/agent-message-queue/commit/e2911642ab37c7080a793a7acfd785276194270f))
* **usage:** expand model price coverage ([#1965](https://github.com/avivsinai/agent-message-queue/issues/1965)) ([6a61147](https://github.com/avivsinai/agent-message-queue/commit/6a61147f951f80e63dd286b31f8227a206259e6d))


### Bug Fixes

* **test:** clear the session routing variables in acp/host and remote/mailbox tests ([#1957](https://github.com/avivsinai/agent-message-queue/issues/1957)) ([a26dcab](https://github.com/avivsinai/agent-message-queue/commit/a26dcab6e9946a2f4aef96da44f37271ce0c8e2b))
* **usage:** refuse unreadable cache writes ([#1970](https://github.com/avivsinai/agent-message-queue/issues/1970)) ([26725e6](https://github.com/avivsinai/agent-message-queue/commit/26725e6835fe1b540354308beff6cd5b9d0c5365))

## [0.230.0](https://github.com/avivsinai/agent-message-queue/compare/v0.229.0...v0.230.0) (2026-12-07)


### Bug Fixes

* **wake:** accept --session on wake check ([#1955](https://github.com/avivsinai/agent-message-queue/issues/1955)) ([0947d24](https://github.com/avivsinai/agent-message-queue/commit/0947d2475ca6783f22f3a8faf062628e61eff39b))

## [0.229.0](https://github.com/avivsinai/agent-message-queue/compare/v0.228.0...v0.229.0) (2026-12-07)


### Bug Fixes

* **bridge:** say which handles --allow-in names ([#1952](https://github.com/avivsinai/agent-message-queue/issues/1952)) ([9331d25](https://github.com/avivsinai/agent-message-queue/commit/9331d2543a0c51a0c1d307f6632b6f88ae807708))
* **wake:** settle the self-upgrade attempt of the running image ([#1951](https://github.com/avivsinai/agent-message-queue/issues/1951)) ([dd8524f](https://github.com/avivsinai/agent-message-queue/commit/dd8524f60c62750d52c1d79d2feb77dea8f71046))

## [0.228.0](https://github.com/avivsinai/agent-message-queue/compare/v0.227.0...v0.228.0) (2026-12-07)


### Bug Fixes

* **remote:** remove the double punctuation in the doctor version note ([#1948](https://github.com/avivsinai/agent-message-queue/issues/1948)) ([3449c3c](https://github.com/avivsinai/agent-message-queue/commit/3449c3ce7b9b76ca6920550f6f8deb554e7e14eb))

## [0.227.0](https://github.com/avivsinai/agent-message-queue/compare/v0.226.0...v0.227.0) (2026-12-07)


### Features

* **board:** take a newer installed release at a quiet moment ([#1942](https://github.com/avivsinai/agent-message-queue/issues/1942)) ([6c11205](https://github.com/avivsinai/agent-message-queue/commit/6c112054da2e9106bd9819d8dc13ea65287ec483))
* **bridge:** take a newer installed release at a quiet moment ([#1946](https://github.com/avivsinai/agent-message-queue/issues/1946)) ([8a9f6c5](https://github.com/avivsinai/agent-message-queue/commit/8a9f6c58d740d739f78e488703d11e91441dfd27))

## [0.226.0](https://github.com/avivsinai/agent-message-queue/compare/v0.225.1...v0.226.0) (2026-12-07)


### Features

* **remote:** take a newer installed release at a quiet moment ([#1941](https://github.com/avivsinai/agent-message-queue/issues/1941)) ([08b1b09](https://github.com/avivsinai/agent-message-queue/commit/08b1b0901df0c1a1bc8d8448eed15937cc3765d7))
* **wake:** one switch turns self-upgrade off for the wake and the keepalive ([#1944](https://github.com/avivsinai/agent-message-queue/issues/1944)) ([10aba89](https://github.com/avivsinai/agent-message-queue/commit/10aba891c183902c5e814f7e02dda1c6d66b1960))


### Bug Fixes

* **remote:** keep a consent-key removal after a failed delete and a restart ([#1943](https://github.com/avivsinai/agent-message-queue/issues/1943)) ([7a2bfee](https://github.com/avivsinai/agent-message-queue/commit/7a2bfee36d772f28d33621d7bbe856ed5aaba349))

## [0.225.1](https://github.com/avivsinai/agent-message-queue/compare/v0.225.0...v0.225.1) (2026-12-06)


### Bug Fixes

* **board:** publish no empty account row for a home with unread files ([#1939](https://github.com/avivsinai/agent-message-queue/issues/1939)) ([89e9f17](https://github.com/avivsinai/agent-message-queue/commit/89e9f17cf8b1ca27b4837f6577c3f2d1e068cd0d))

## [0.225.0](https://github.com/avivsinai/agent-message-queue/compare/v0.224.0...v0.225.0) (2026-12-06)


### Bug Fixes

* **board:** keep each login's limit, kind and coverage apart on the Cost view ([#1937](https://github.com/avivsinai/agent-message-queue/issues/1937)) ([33e3980](https://github.com/avivsinai/agent-message-queue/commit/33e3980fa8d3e9987c8934fff42f59a025faf3ff))
* **board:** keep each login's limits and coverage apart in the usage readers ([a3dd2a5](https://github.com/avivsinai/agent-message-queue/commit/a3dd2a5499f99ab106c243d15879668e29e0b387))

## [0.224.0](https://github.com/avivsinai/agent-message-queue/compare/v0.223.0...v0.224.0) (2026-12-06)


### Bug Fixes

* **board:** bound usage queries by the report clock ([#1933](https://github.com/avivsinai/agent-message-queue/issues/1933)) ([139e7c5](https://github.com/avivsinai/agent-message-queue/commit/139e7c588012859fd56e0096674f3a038e19f834))
* **board:** price one-hour Pi cache writes at their actual rate ([#1934](https://github.com/avivsinai/agent-message-queue/issues/1934)) ([075fd57](https://github.com/avivsinai/agent-message-queue/commit/075fd572e1bdcf3a9e0c87c99443117501713cb7))

## [0.223.0](https://github.com/avivsinai/agent-message-queue/compare/v0.222.0...v0.223.0) (2026-12-06)


### Features

* **board:** show remaining subscription allowances on the Cost page ([#1931](https://github.com/avivsinai/agent-message-queue/issues/1931)) ([5421dfc](https://github.com/avivsinai/agent-message-queue/commit/5421dfcc522d327181a156efe333974ed4044293))


### Bug Fixes

* **board:** inherit native account identity for Claude subagents ([#1930](https://github.com/avivsinai/agent-message-queue/issues/1930)) ([9abea90](https://github.com/avivsinai/agent-message-queue/commit/9abea909d6e5802bdd0bc01ccd81e514ca5d5c64))

## [0.222.0](https://github.com/avivsinai/agent-message-queue/compare/v0.221.0...v0.222.0) (2026-12-06)


### Features

* **board:** show current allowances and costs by billing kind ([#1926](https://github.com/avivsinai/agent-message-queue/issues/1926)) ([b6528cc](https://github.com/avivsinai/agent-message-queue/commit/b6528ccbf6fbdede40ff971df5f948120d67f38d))


### Bug Fixes

* **board:** attribute Claude subscriptions and unify home account keys ([#1928](https://github.com/avivsinai/agent-message-queue/issues/1928)) ([a503ae4](https://github.com/avivsinai/agent-message-queue/commit/a503ae490cfd076c0865c7c5bc4ec4e7656c0a5a))
* **board:** preserve per-account plan facts and provider identity ([#1923](https://github.com/avivsinai/agent-message-queue/issues/1923)) ([ab9b4d7](https://github.com/avivsinai/agent-message-queue/commit/ab9b4d71adb87d59387f2ad37937da7a9424fa8b))
* **board:** read a large usage home to full coverage across watch passes ([8ba63ea](https://github.com/avivsinai/agent-message-queue/commit/8ba63ea8bc4904a02db39253db8a288b21524210))
* **ci:** skip secret scans for closed pull requests ([#1918](https://github.com/avivsinai/agent-message-queue/issues/1918)) ([0f8a3b6](https://github.com/avivsinai/agent-message-queue/commit/0f8a3b67af5678790aa544204cb56575e9881f4f))
* **cleanup:** retain unresolved bridged history by occurrence path ([#1921](https://github.com/avivsinai/agent-message-queue/issues/1921)) ([ec08ca0](https://github.com/avivsinai/agent-message-queue/commit/ec08ca0623f6e9495682cfbb907439b11bfa7aab))
* **cli:** refuse oversized messages before any mail publication ([#1922](https://github.com/avivsinai/agent-message-queue/issues/1922)) ([b72a9f5](https://github.com/avivsinai/agent-message-queue/commit/b72a9f5c8baffb40fc8b98c58e6fdb1310d8d8fe))
* **followup:** settle reminders only within their routing target ([#1927](https://github.com/avivsinai/agent-message-queue/issues/1927)) ([cc83941](https://github.com/avivsinai/agent-message-queue/commit/cc83941911b56a5e9e57970cea785915a09abb99))
* **remote:** allow protocol-bounded result envelopes in IPC replies ([#1925](https://github.com/avivsinai/agent-message-queue/issues/1925)) ([10da472](https://github.com/avivsinai/agent-message-queue/commit/10da47265093a9a26469993b3edd43c0b7636435))
* **remote:** never readmit a refused busy tombstone ([#1919](https://github.com/avivsinai/agent-message-queue/issues/1919)) ([e59835a](https://github.com/avivsinai/agent-message-queue/commit/e59835a0dee37ef878d4c5a924dcac91732df3f5))
* **usage:** keep priced turns with their native session ([#1920](https://github.com/avivsinai/agent-message-queue/issues/1920)) ([396150e](https://github.com/avivsinai/agent-message-queue/commit/396150e14262b78b9ebce4eaf008e2c411ac3dad))

## [0.221.0](https://github.com/avivsinai/agent-message-queue/compare/v0.220.0...v0.221.0) (2026-12-06)


### Features

* **board:** redesign the board page and add a favicon ([#1913](https://github.com/avivsinai/agent-message-queue/issues/1913)) ([bcf4ab1](https://github.com/avivsinai/agent-message-queue/commit/bcf4ab1a575ce10988c5e5d02842710ff881ac44))
* **board:** relay live status-line facts ([#1912](https://github.com/avivsinai/agent-message-queue/issues/1912)) ([9c58c19](https://github.com/avivsinai/agent-message-queue/commit/9c58c1914991d4e9be91e523fb2d8ada94eecd5e))


### Bug Fixes

* **board:** count a copied Claude session once ([#1910](https://github.com/avivsinai/agent-message-queue/issues/1910)) ([d0f821e](https://github.com/avivsinai/agent-message-queue/commit/d0f821e7f2215ef7e23e3187c4ad44d9a87562b7))
* **board:** count each Codex request once ([#1911](https://github.com/avivsinai/agent-message-queue/issues/1911)) ([3b73c80](https://github.com/avivsinai/agent-message-queue/commit/3b73c8059b67fc34c497429f359885f18e36e22a))
* **board:** keep usage sums exact in the model ([#1914](https://github.com/avivsinai/agent-message-queue/issues/1914)) ([a3495be](https://github.com/avivsinai/agent-message-queue/commit/a3495beaf881e4272569219fe7bde3cde781ff2f))

## [0.220.0](https://github.com/avivsinai/agent-message-queue/compare/v0.219.0...v0.220.0) (2026-12-06)


### Bug Fixes

* **setup:** refuse a declaration larger than setup reads before the write ([#1908](https://github.com/avivsinai/agent-message-queue/issues/1908)) ([128e001](https://github.com/avivsinai/agent-message-queue/commit/128e001709952650142d025289c90169049de66f))

## [0.219.0](https://github.com/avivsinai/agent-message-queue/compare/v0.218.0...v0.219.0) (2026-12-04)


### Features

* **setup:** copy a saved fleet into a project with --fleet ([#1903](https://github.com/avivsinai/agent-message-queue/issues/1903)) ([5d8885f](https://github.com/avivsinai/agent-message-queue/commit/5d8885f80cb6149a05b8cdcdc21ce543abee35c0))

## [0.218.0](https://github.com/avivsinai/agent-message-queue/compare/v0.217.0...v0.218.0) (2026-12-04)


### Features

* **skills:** add builder and reviewer seat skills for launch roles ([#1904](https://github.com/avivsinai/agent-message-queue/issues/1904)) ([9567ebe](https://github.com/avivsinai/agent-message-queue/commit/9567ebe336b77f6c897f95645cd9d5dc1a5edcde))

## [0.217.0](https://github.com/avivsinai/agent-message-queue/compare/v0.216.0...v0.217.0) (2026-12-04)


### Features

* **doctor:** show a pi bridge that is not loaded on a running seat ([#1898](https://github.com/avivsinai/agent-message-queue/issues/1898)) ([aeef8dd](https://github.com/avivsinai/agent-message-queue/commit/aeef8ddc6c807eac6c2934283ac00caa294796c1))

## [0.216.0](https://github.com/avivsinai/agent-message-queue/compare/v0.215.0...v0.216.0) (2026-12-04)


### Bug Fixes

* **board:** keep the session in a prompt notice for an ambiguous handle ([#1888](https://github.com/avivsinai/agent-message-queue/issues/1888)) ([86790fa](https://github.com/avivsinai/agent-message-queue/commit/86790fa68130d5bc4a36eb37432fa44d803c150b))
* **cli:** refuse a session name that the base root keeps for its own state ([#1890](https://github.com/avivsinai/agent-message-queue/issues/1890)) ([9bfe03e](https://github.com/avivsinai/agent-message-queue/commit/9bfe03eb88b2221eb445197722cd5807884b6fe1))

## [0.215.0](https://github.com/avivsinai/agent-message-queue/compare/v0.214.0...v0.215.0) (2026-12-04)


### ⚠ BREAKING CHANGES

* **bridge:** `amq-bridge ring`, the top-level HTTPS rendezvous loop and `amq-bridge enqueue` for a destination with no pinned v3 peer are removed. Each one prints one line on stderr and exits 2.
* **cli:** `amq integration symphony` (init, emit) and `amq integration kanban bridge` are removed. Every invocation of `amq integration` (bare, any subcommand, `--help`) prints one line on stderr naming the command as removed, names the replacement (emit ordinary AMQ messages directly with `amq send`; for symphony: remove the "AMQ MANAGED" block from WORKFLOW.md) and exits 2. The `--help` row on the same line refuses the same way: the command does not exist, there is nothing to document. `amq --help` no longer lists `integration`.

### Features

* **bridge:** remove HTTPS courier commands ([#1800](https://github.com/avivsinai/agent-message-queue/issues/1800)) ([c1db399](https://github.com/avivsinai/agent-message-queue/commit/c1db3998bc30b83c77a89376edc138b110707486))
* **cli:** remove the integration adapters ([#1801](https://github.com/avivsinai/agent-message-queue/issues/1801)) ([3c5407e](https://github.com/avivsinai/agent-message-queue/commit/3c5407ecb60b6005b3b81ca8e1aa4b7e885b0624))

## [0.214.0](https://github.com/avivsinai/agent-message-queue/compare/v0.213.0...v0.214.0) (2026-12-03)


### Bug Fixes

* **remote:** refresh doctor when the DM subscription changes ([#1883](https://github.com/avivsinai/agent-message-queue/issues/1883)) ([9aa74e6](https://github.com/avivsinai/agent-message-queue/commit/9aa74e63cec41589168636fa5fe53215126965de))

## [0.213.0](https://github.com/avivsinai/agent-message-queue/compare/v0.212.0...v0.213.0) (2026-12-03)


### Bug Fixes

* **launch:** report unattempted conversations on refusal ([#1879](https://github.com/avivsinai/agent-message-queue/issues/1879)) ([45dceb1](https://github.com/avivsinai/agent-message-queue/commit/45dceb16005f49a8cb859c7c19c7b610f0415f2f))

## [0.212.0](https://github.com/avivsinai/agent-message-queue/compare/v0.211.0...v0.212.0) (2026-12-03)


### Features

* **launch:** recover a Rex layout after a server restart ([#1878](https://github.com/avivsinai/agent-message-queue/issues/1878)) ([9de67dc](https://github.com/avivsinai/agent-message-queue/commit/9de67dc91949b9e811b49252c692f348992c95ee))


### Bug Fixes

* **launch:** check every Rex seat ticket before a restarted layout is adopted ([#1880](https://github.com/avivsinai/agent-message-queue/issues/1880)) ([8d8918f](https://github.com/avivsinai/agent-message-queue/commit/8d8918fc063da5a9632b92c23e5f50aea8d3b555))

## [0.211.0](https://github.com/avivsinai/agent-message-queue/compare/v0.210.0...v0.211.0) (2026-12-03)


### Bug Fixes

* **codex:** name AMQ hooks and identify untrusted dialog events ([#1876](https://github.com/avivsinai/agent-message-queue/issues/1876)) ([ccd507e](https://github.com/avivsinai/agent-message-queue/commit/ccd507e76bd5dff79366c9c8a80541fd3d260afd))

## [0.210.0](https://github.com/avivsinai/agent-message-queue/compare/v0.209.0...v0.210.0) (2026-12-03)


### Features

* **cli:** report recipient state for partial JSON delivery ([#1872](https://github.com/avivsinai/agent-message-queue/issues/1872)) ([8fd68a6](https://github.com/avivsinai/agent-message-queue/commit/8fd68a660ffd30234d608741ee1ad5e9b579bb90))
* **coop:** point recovered seats to their owed requests ([#1873](https://github.com/avivsinai/agent-message-queue/issues/1873)) ([94563ef](https://github.com/avivsinai/agent-message-queue/commit/94563ef16d96e19d3f46633a2ce7bad3e91cf3a9))
* **doctor:** report missing and outdated co-op hook commands ([#1874](https://github.com/avivsinai/agent-message-queue/issues/1874)) ([97412ae](https://github.com/avivsinai/agent-message-queue/commit/97412ae1cbd0ce783e5a46b04bcd0f16ca728dee))


### Bug Fixes

* **release:** retry the merged PR lookup when GitHub returns an empty list ([#1871](https://github.com/avivsinai/agent-message-queue/issues/1871)) ([7663fc9](https://github.com/avivsinai/agent-message-queue/commit/7663fc9b0ef5654b7b5601deb61b8596c28b1f34))

## [0.209.0](https://github.com/avivsinai/agent-message-queue/compare/v0.208.0...v0.209.0) (2026-12-02)


### Features

* **launch:** name a reusable role for a seat in launch.json ([#1813](https://github.com/avivsinai/agent-message-queue/issues/1813)) ([8e3c6d7](https://github.com/avivsinai/agent-message-queue/commit/8e3c6d7c5d8930a7e42b3748f2c2080a8396236c))
* **launch:** recover an exited Rex seat in its place ([#1864](https://github.com/avivsinai/agent-message-queue/issues/1864)) ([8777bad](https://github.com/avivsinai/agent-message-queue/commit/8777bad8c46c83073b1c80aeb4be8d6270cbb182))


### Bug Fixes

* **launch:** do not name the binding's panes when the Rex binding does not read ([#1867](https://github.com/avivsinai/agent-message-queue/issues/1867)) ([0a2c00e](https://github.com/avivsinai/agent-message-queue/commit/0a2c00ec913b3e01ba4277f48a488a4335321bdd))

## [0.208.0](https://github.com/avivsinai/agent-message-queue/compare/v0.207.0...v0.208.0) (2026-12-02)


### Bug Fixes

* **scripts:** skip build checks for deletion-only pushes ([#1861](https://github.com/avivsinai/agent-message-queue/issues/1861)) ([9fad400](https://github.com/avivsinai/agent-message-queue/commit/9fad400451992c74277ed292c192c78313e2a2af))
* **send:** warn when the receiver cannot reply ([#1860](https://github.com/avivsinai/agent-message-queue/issues/1860)) ([bbda87e](https://github.com/avivsinai/agent-message-queue/commit/bbda87efd377400b4d2f9bdcbc659fd81ebd3c6c))


### Performance Improvements

* **board:** answer a page poll without reading the publication ([#1856](https://github.com/avivsinai/agent-message-queue/issues/1856)) ([e34f021](https://github.com/avivsinai/agent-message-queue/commit/e34f021bb5ca267c2ebe0d79a578be3f6129587f))
* **board:** do not start a pass for a heartbeat ([#1859](https://github.com/avivsinai/agent-message-queue/issues/1859)) ([51cd533](https://github.com/avivsinai/agent-message-queue/commit/51cd533d8cbf42d87fce8b6fd9bf58ff0c114de2))
* **board:** keep the count of later messages, not the list ([99a0db8](https://github.com/avivsinai/agent-message-queue/commit/99a0db89cd37e6fc4ed9879c75618ac310440fe9))
* **board:** reduce allocations while publishing a sync pass ([81b1191](https://github.com/avivsinai/agent-message-queue/commit/81b119173914ec6e600a980912e107ccb664f44f))
* **keepalive:** skip disabled session-start reattach ([3a5f92a](https://github.com/avivsinai/agent-message-queue/commit/3a5f92a9f4359cc035a3e0266915fcef339510f9))
* **mailbox:** inspect only the mailboxes each command uses ([#1858](https://github.com/avivsinai/agent-message-queue/issues/1858)) ([80f341c](https://github.com/avivsinai/agent-message-queue/commit/80f341c0c42d69bd0ff47a89448feb465dc8d4e0))
* **presence:** refresh last-seen without disk syncs ([#1855](https://github.com/avivsinai/agent-message-queue/issues/1855)) ([385df90](https://github.com/avivsinai/agent-message-queue/commit/385df90d35136e131e91986663f4526d7d53e76c))
* **remote:** verify the machine grant once per change ([#1863](https://github.com/avivsinai/agent-message-queue/issues/1863)) ([91217ad](https://github.com/avivsinai/agent-message-queue/commit/91217adc0389bc8a2f109dc4bdc41d8674081bb5))
* **thread:** reuse known headers when listing board history ([#1857](https://github.com/avivsinai/agent-message-queue/issues/1857)) ([0c5b17a](https://github.com/avivsinai/agent-message-queue/commit/0c5b17a6b3c99c965b5f0120afcebc574b2f54dc))
* **trace:** read each message header once ([#1862](https://github.com/avivsinai/agent-message-queue/issues/1862)) ([d1346c5](https://github.com/avivsinai/agent-message-queue/commit/d1346c51f5c1dad919fdd04b9cfb2128c8b6dce7))

## [0.207.0](https://github.com/avivsinai/agent-message-queue/compare/v0.206.0...v0.207.0) (2026-12-02)


### Bug Fixes

* **board:** read ready_grace, dialog_wait and decided_window from board.json ([6ea3da5](https://github.com/avivsinai/agent-message-queue/commit/6ea3da59180754dbacb1ba989bfc05cf444db0a5))
* **wake:** name the seat, project and session in notices for a person ([0eae4db](https://github.com/avivsinai/agent-message-queue/commit/0eae4dbad2454f66301f851a1f0fe0b4d4b9fb39))

## [0.206.0](https://github.com/avivsinai/agent-message-queue/compare/v0.205.0...v0.206.0) (2026-12-02)


### Bug Fixes

* **launch:** guide recovery for stale conversation ([3badf35](https://github.com/avivsinai/agent-message-queue/commit/3badf35917e33bba7abcbcf3437291d0032ca4e6))

## [0.205.0](https://github.com/avivsinai/agent-message-queue/compare/v0.204.0...v0.205.0) (2026-12-02)


### Bug Fixes

* **launch:** restart an unsaved Claude conversation with its recorded ID ([06057db](https://github.com/avivsinai/agent-message-queue/commit/06057db66b44ec21f915dba29c31af98bb800660))

## [0.204.0](https://github.com/avivsinai/agent-message-queue/compare/v0.203.0...v0.204.0) (2026-12-02)


### Bug Fixes

* **board:** republish when the writer version changes ([b3f2835](https://github.com/avivsinai/agent-message-queue/commit/b3f28359209f972adb8c27aefc72d480485f9df9))

## [0.203.0](https://github.com/avivsinai/agent-message-queue/compare/v0.202.0...v0.203.0) (2026-12-02)


### Bug Fixes

* **board:** explain an old publisher after an upgrade ([3a4e7f5](https://github.com/avivsinai/agent-message-queue/commit/3a4e7f5c6e85060de6140f46fe3d0286a453216c))
* **launch:** report exited Ghostty seats that require manual recovery ([221d8cd](https://github.com/avivsinai/agent-message-queue/commit/221d8cd4c2519b8a974f639ce54e26a47a89c3c3))

## [0.202.0](https://github.com/avivsinai/agent-message-queue/compare/v0.201.0...v0.202.0) (2026-12-02)


### Bug Fixes

* **launch:** resume an exited Ghostty seat in its own pane ([100c490](https://github.com/avivsinai/agent-message-queue/commit/100c49012ce228984ec3684c264035330f50f7cd))

## [0.201.0](https://github.com/avivsinai/agent-message-queue/compare/v0.200.0...v0.201.0) (2026-12-01)


### Bug Fixes

* **board:** verify message evidence when a read needs it ([2933103](https://github.com/avivsinai/agent-message-queue/commit/29331033471a8f86ed9526246e12c07a878b10c1))
* **launch:** tell Ghostty users to wait for a live seat process ([846e0d2](https://github.com/avivsinai/agent-message-queue/commit/846e0d2fc0c4c84e7fcee7b3ec611967ca793f05))
* **wake:** name each skipped harness when --harness all is absent ([0bab200](https://github.com/avivsinai/agent-message-queue/commit/0bab200400f6d7c2a078756846cf662c18ab3720))

## [0.200.0](https://github.com/avivsinai/agent-message-queue/compare/v0.199.0...v0.200.0) (2026-12-01)


### Features

* **launch:** resume an exited Ghostty seat in its window ([d47594b](https://github.com/avivsinai/agent-message-queue/commit/d47594bf780a319689cb71a1bc5b0095ddb6497f))


### Bug Fixes

* **launch:** preserve authorized identity in committed results ([ee6d771](https://github.com/avivsinai/agent-message-queue/commit/ee6d771ccc491bacb61181ed84aee89150dc654d))
* **lint:** wait for another lint runner ([534d959](https://github.com/avivsinai/agent-message-queue/commit/534d9590ba6e0238858c34716d2c2022e47a5f50))

## [0.199.0](https://github.com/avivsinai/agent-message-queue/compare/v0.198.0...v0.199.0) (2026-12-01)


### Features

* **launch:** open agents in Rex tabs and panes with amq launch ([e72845f](https://github.com/avivsinai/agent-message-queue/commit/e72845f0cceec09b0bf85729d2dc5256937b6988))


### Performance Improvements

* **board:** reuse thread evidence when projecting requests ([894555d](https://github.com/avivsinai/agent-message-queue/commit/894555d105a4b42bd5d2232327ac053d2daf05a4))

## [0.198.0](https://github.com/avivsinai/agent-message-queue/compare/v0.197.0...v0.198.0) (2026-12-01)


### Bug Fixes

* **send:** route from-session over custom base ([b4d4b7c](https://github.com/avivsinai/agent-message-queue/commit/b4d4b7cf6dc19c055b717d4e3803b737d35e9fae))

## [0.197.0](https://github.com/avivsinai/agent-message-queue/compare/v0.196.0...v0.197.0) (2026-12-01)


### Bug Fixes

* **launch:** give each fresh Grok seat its own conversation id ([2175e70](https://github.com/avivsinai/agent-message-queue/commit/2175e705b07706d2ad9187d8e172197abdfb4c06))
* **launch:** return action-required for uncertain backend mutations ([a458824](https://github.com/avivsinai/agent-message-queue/commit/a458824018dacb325b0696e5874284ae9d930a0e))

## [0.196.0](https://github.com/avivsinai/agent-message-queue/compare/v0.195.0...v0.196.0) (2026-12-01)


### Bug Fixes

* **launch:** keep terminal control out of machine output ([6a3f5b6](https://github.com/avivsinai/agent-message-queue/commit/6a3f5b617b8ce38e8559395e81a85891cd3858ad))
* **swarm:** enforce bridge and error contracts ([89b6a68](https://github.com/avivsinai/agent-message-queue/commit/89b6a68fc9fbc64763552913d22d7c8bbc56a65a))

## [0.195.0](https://github.com/avivsinai/agent-message-queue/compare/v0.194.0...v0.195.0) (2026-12-01)


### Bug Fixes

* **cli:** who text names why registration fell back to unregistered ([c67920a](https://github.com/avivsinai/agent-message-queue/commit/c67920aadb2aef416a04b5b50bf297c11c4536c3))
* **launch:** attach without a tmux client ([95918f0](https://github.com/avivsinai/agent-message-queue/commit/95918f0d6fa21264d13b18bde2fd8d760b652809))
* **receipts:** retain bridged sender on drain ([b9464f1](https://github.com/avivsinai/agent-message-queue/commit/b9464f18f14eaae3f0e6c5faff02a6f6ffebfaea))

## [0.194.0](https://github.com/avivsinai/agent-message-queue/compare/v0.193.0...v0.194.0) (2026-12-01)


### Bug Fixes

* **cli:** keep configured queue root in status displays ([a84bd8c](https://github.com/avivsinai/agent-message-queue/commit/a84bd8cf0642cd4ba461a7fa12b0fc53ad502054))
* **launch:** fence renamed tmux sessions by generation ([10ac609](https://github.com/avivsinai/agent-message-queue/commit/10ac6095bb004526972dfe940bc92d892050b4e6))
* **launch:** let ACP own its conversation record ([67b1ca6](https://github.com/avivsinai/agent-message-queue/commit/67b1ca6a26e8af02d6749cf88421cc0e31be3ea5))
* **wake:** log why a wake ends ([332e717](https://github.com/avivsinai/agent-message-queue/commit/332e717b76560c2094edb0ec23e027a461dd26e4))

## [0.193.0](https://github.com/avivsinai/agent-message-queue/compare/v0.192.0...v0.193.0) (2026-12-01)


### Bug Fixes

* **launch:** fence tmux recreation behind generation evidence ([98b7eb9](https://github.com/avivsinai/agent-message-queue/commit/98b7eb909347f2fbfed084401302505fc063e1f9))
* **launch:** print recovery evidence in human output ([d0e7df2](https://github.com/avivsinai/agent-message-queue/commit/d0e7df269dc7dfcddc441579c171bf0fdf8bf81d))
* **scripts:** gate PR bodies against changelog doubles and file references ([355c63a](https://github.com/avivsinai/agent-message-queue/commit/355c63a1585d39dbb8217841e1243d154ce95688))

## [0.192.0](https://github.com/avivsinai/agent-message-queue/compare/v0.191.0...v0.192.0) (2026-12-01)


### Bug Fixes

* **cli:** remove release timing from removal warnings ([7681c75](https://github.com/avivsinai/agent-message-queue/commit/7681c7520f83746bf184698e8af92afa478d6dd9))

## [0.191.0](https://github.com/avivsinai/agent-message-queue/compare/v0.190.0...v0.191.0) (2026-11-30)


### Bug Fixes

* **board:** give seats a grace before lead notices ([c9cc017](https://github.com/avivsinai/agent-message-queue/commit/c9cc017472467274a5e75395eb6e189c1c0b619b))

## [0.190.0](https://github.com/avivsinai/agent-message-queue/compare/v0.189.0...v0.190.0) (2026-11-30)


### Bug Fixes

* **launch:** preserve nonterminal identity acquisition ([f4ba4f9](https://github.com/avivsinai/agent-message-queue/commit/f4ba4f9179415ce6557bb3b2530cb8876e8a5634))
* **setup:** accept the main layout ([fcc6480](https://github.com/avivsinai/agent-message-queue/commit/fcc648050c7080c3f0ecee5c71ffadd4ae548f56))
* **wake:** avoid false parked offer ordinals ([1914456](https://github.com/avivsinai/agent-message-queue/commit/1914456f652a92ba22ccbb7c50584391299d288b))


### Performance Improvements

* **board:** checkpoint watch usage reads ([b6de0b3](https://github.com/avivsinai/agent-message-queue/commit/b6de0b3c429afd5aeb23481998eedec7ca6aca4a))

## [0.189.0](https://github.com/avivsinai/agent-message-queue/compare/v0.188.0...v0.189.0) (2026-11-30)


### Bug Fixes

* **wake:** a model outage no longer parks every doorbell ([#1772](https://github.com/avivsinai/agent-message-queue/issues/1772)) ([032681f](https://github.com/avivsinai/agent-message-queue/commit/032681f566aabc7fa00cfee635b395bc35e84196))

## [0.188.0](https://github.com/avivsinai/agent-message-queue/compare/v0.187.0...v0.188.0) (2026-11-30)


### ⚠ BREAKING CHANGES

* **board:** amq-board admit and task-scope cancel/reopen are removed. Stored Task.Cancelled, OwnerFact, AdmissionAnchors, Snapshot.Anchors, identity decoding, attachments, withdrawal adoptions and native-binding admissions stay readable. action-scope cancel stays. To cancel at task scope there is no replacement command by design.
* **board:** amq-board move, move-alias, consolidate and adopt --file are removed, and --refresh is no longer accepted. Stored attachments, withdrawals and cancellations stay readable. To move evidence, use detach then attach.

### Features

* **board:** remove the admit and task cancel commands ([#1767](https://github.com/avivsinai/agent-message-queue/issues/1767)) ([4b8f33c](https://github.com/avivsinai/agent-message-queue/commit/4b8f33c5905447a595280bac0fa8789bbfa68f87))
* **board:** remove unused hand-correction commands (move, move-alias, consolidate, adopt --file) and the no-op --refresh flag ([0b26329](https://github.com/avivsinai/agent-message-queue/commit/0b263294fd3486f88f6e05bef1f56a8cc8f2123a))
* **cli:** announce the removal of the integration commands and the ([532600b](https://github.com/avivsinai/agent-message-queue/commit/532600b702354bcb2f29f68aae8ea65cb44da45e))
* **cli:** announce the removal of the integration commands and the bridge courier ([#1769](https://github.com/avivsinai/agent-message-queue/issues/1769)) ([532600b](https://github.com/avivsinai/agent-message-queue/commit/532600b702354bcb2f29f68aae8ea65cb44da45e))
* **launch:** managed launch seat for the Google CLI harness ([#1765](https://github.com/avivsinai/agent-message-queue/issues/1765)) ([1032276](https://github.com/avivsinai/agent-message-queue/commit/1032276b01f610fdbd55d147db35ccb30c89e5ec))


### Bug Fixes

* **board:** an ended seat shows Off, not Stalled ([6877aa3](https://github.com/avivsinai/agent-message-queue/commit/6877aa36cad2bdc48df0185832bfa87882275c61))
* **board:** an ended seat shows Off, not Stalled ([#1770](https://github.com/avivsinai/agent-message-queue/issues/1770)) ([6877aa3](https://github.com/avivsinai/agent-message-queue/commit/6877aa36cad2bdc48df0185832bfa87882275c61))
* **launch:** name the missing-seat remedy for Ghostty inspect_unknown ([f6b8a0f](https://github.com/avivsinai/agent-message-queue/commit/f6b8a0f4a1dc4e2bc89e72fa34da0497493976b9))
* **launch:** name the missing-seat remedy for Ghostty inspect_unknown ([#1768](https://github.com/avivsinai/agent-message-queue/issues/1768)) ([f6b8a0f](https://github.com/avivsinai/agent-message-queue/commit/f6b8a0f4a1dc4e2bc89e72fa34da0497493976b9))


### Performance Improvements

* **board:** reuse verified watch publications ([#1766](https://github.com/avivsinai/agent-message-queue/issues/1766)) ([c943c0c](https://github.com/avivsinai/agent-message-queue/commit/c943c0ce9cbe527ead2d6b2cdd6b2df82cb79e8a))

## [0.187.0](https://github.com/avivsinai/agent-message-queue/compare/v0.186.0...v0.187.0) (2026-11-30)


### Features

* **launch:** add layout=main for Ghostty and tmux backends ([#1760](https://github.com/avivsinai/agent-message-queue/issues/1760)) ([9625623](https://github.com/avivsinai/agent-message-queue/commit/96256232b5cdf8edf037caf2c09a33668ccb4545))


### Bug Fixes

* **board:** passive unread mail no longer marks a seat stalled ([#1759](https://github.com/avivsinai/agent-message-queue/issues/1759)) ([cfeb216](https://github.com/avivsinai/agent-message-queue/commit/cfeb216d8a79ef61de1c3b277ef76f4db657021a))
* **board:** seat-first ready floor routing ([#1762](https://github.com/avivsinai/agent-message-queue/issues/1762)) ([26ed5ed](https://github.com/avivsinai/agent-message-queue/commit/26ed5ed661ea0a3f38a61783a46564c54147a464))
* **build:** exclude .git from the format gate Go file list ([#1758](https://github.com/avivsinai/agent-message-queue/issues/1758)) ([94f7956](https://github.com/avivsinai/agent-message-queue/commit/94f7956c039a80b240fcf30ac293d20cd5b79e80))
* **launch:** name the managed seat from the provider argv, not the joined line ([#1761](https://github.com/avivsinai/agent-message-queue/issues/1761)) ([bf993ca](https://github.com/avivsinai/agent-message-queue/commit/bf993caa0cfa2a09706e537ca2ee2f7ca9da691f))

## [0.186.0](https://github.com/avivsinai/agent-message-queue/compare/v0.185.0...v0.186.0) (2026-11-30)


### ⚠ BREAKING CHANGES

* **board:** remove the local-model suggest+classify pipeline (owner decision required) ([#1744](https://github.com/avivsinai/agent-message-queue/issues/1744))

### Features

* **board:** remove the local-model suggest+classify pipeline (owner decision required) ([#1744](https://github.com/avivsinai/agent-message-queue/issues/1744)) ([bf4d22e](https://github.com/avivsinai/agent-message-queue/commit/bf4d22e342beb4ea0dc7beb4e2b2b98864566686))


### Bug Fixes

* **relay:** tolerate transient Darwin stop state in tests ([#1755](https://github.com/avivsinai/agent-message-queue/issues/1755)) ([52c6ec1](https://github.com/avivsinai/agent-message-queue/commit/52c6ec14a986ed451d730f0032e54df9638c7495))

## [0.185.0](https://github.com/avivsinai/agent-message-queue/compare/v0.184.0...v0.185.0) (2026-11-30)


### Bug Fixes

* **board:** show seats of a queue with no sessions on the Floor ([77861b4](https://github.com/avivsinai/agent-message-queue/commit/77861b486e99826421c5289a0bbfeca8532edda8))
* **board:** show seats of a queue with no sessions on the Floor ([#1752](https://github.com/avivsinai/agent-message-queue/issues/1752)) ([77861b4](https://github.com/avivsinai/agent-message-queue/commit/77861b486e99826421c5289a0bbfeca8532edda8))


### Performance Improvements

* **board:** the watch reads the sources when something changes, not every minute ([#1753](https://github.com/avivsinai/agent-message-queue/issues/1753)) ([c3e4f6b](https://github.com/avivsinai/agent-message-queue/commit/c3e4f6b4c407bdc8c5ab754b3e7b7dfc76097966))

## [0.184.0](https://github.com/avivsinai/agent-message-queue/compare/v0.183.0...v0.184.0) (2026-11-30)


### Bug Fixes

* **board:** keep the stale notice and Floor layout together ([#1742](https://github.com/avivsinai/agent-message-queue/issues/1742)) ([2216908](https://github.com/avivsinai/agent-message-queue/commit/2216908dd0e716aee2738c4a1f900108931270b8))
* **board:** the Floor shows the worst five problems first and says setup once ([#1745](https://github.com/avivsinai/agent-message-queue/issues/1745)) ([63d8935](https://github.com/avivsinai/agent-message-queue/commit/63d8935183e04229af67cb36379d7042ff58c0a1))
* **wake:** log Pi bridge holds at transitions ([#1743](https://github.com/avivsinai/agent-message-queue/issues/1743)) ([cfe39f1](https://github.com/avivsinai/agent-message-queue/commit/cfe39f128ccb1bbe161bac308bc164ecc31fbf9a))

## [0.183.0](https://github.com/avivsinai/agent-message-queue/compare/v0.182.0...v0.183.0) (2026-11-29)


### Bug Fixes

* **board:** an unchanged watch pass writes nothing ([#1736](https://github.com/avivsinai/agent-message-queue/issues/1736)) ([d0c7fd8](https://github.com/avivsinai/agent-message-queue/commit/d0c7fd88652bbb4cff2da34ece92b335c441a680))
* **board:** the decider is a root and a handle ([#1732](https://github.com/avivsinai/agent-message-queue/issues/1732)) ([c7dc69f](https://github.com/avivsinai/agent-message-queue/commit/c7dc69f540414d72010caef5baaf66757ed58ee4))
* **board:** the page says each thing once and in order ([#1734](https://github.com/avivsinai/agent-message-queue/issues/1734)) ([34d6a0c](https://github.com/avivsinai/agent-message-queue/commit/34d6a0cd64c7322b0c48d08610da4924f0426f08))

## [0.182.0](https://github.com/avivsinai/agent-message-queue/compare/v0.181.0...v0.182.0) (2026-11-29)


### Bug Fixes

* **board:** read evidence stays with the exact answer ([#1728](https://github.com/avivsinai/agent-message-queue/issues/1728)) ([a4cf116](https://github.com/avivsinai/agent-message-queue/commit/a4cf1160b062e55b13af418fa19c39350e953730))
* **wake:** scope Pi busy holds to current unread mail ([#1731](https://github.com/avivsinai/agent-message-queue/issues/1731)) ([7dba85e](https://github.com/avivsinai/agent-message-queue/commit/7dba85e1060f804cb78ac693bd214c976dc36370))

## [0.181.0](https://github.com/avivsinai/agent-message-queue/compare/v0.180.0...v0.181.0) (2026-11-29)


### Features

* **board:** every task card names its owner and whether it can be undone ([#1718](https://github.com/avivsinai/agent-message-queue/issues/1718)) ([c1e687f](https://github.com/avivsinai/agent-message-queue/commit/c1e687f47b3ef7bf11ec5e223a396e41e7dbc9d8))


### Bug Fixes

* **board:** owner answers and overrules in a project without sessions ([#1725](https://github.com/avivsinai/agent-message-queue/issues/1725)) ([4671aab](https://github.com/avivsinai/agent-message-queue/commit/4671aab9648243c109f19354c61f466225aea93d))
* **hooks:** absent permission-hook binary is quiet and exits zero ([#1726](https://github.com/avivsinai/agent-message-queue/issues/1726)) ([54dd90a](https://github.com/avivsinai/agent-message-queue/commit/54dd90afd3659a9c85f015786f86515e146cdfde))

## [0.180.0](https://github.com/avivsinai/agent-message-queue/compare/v0.179.0...v0.180.0) (2026-11-29)


### Features

* **board:** fit the default fleet view to the terminal ([#1716](https://github.com/avivsinai/agent-message-queue/issues/1716)) ([c722f49](https://github.com/avivsinai/agent-message-queue/commit/c722f49f062910ba198529e39531ba0ff571939a))
* **board:** overrule a recorded decision from the live page ([#1715](https://github.com/avivsinai/agent-message-queue/issues/1715)) ([1b1d384](https://github.com/avivsinai/agent-message-queue/commit/1b1d384491eb44dbbdf9b682351d374bd2aa8594))
* **board:** record read evidence for recent answers ([#1713](https://github.com/avivsinai/agent-message-queue/issues/1713)) ([382f67c](https://github.com/avivsinai/agent-message-queue/commit/382f67c65292b3041e0d6bde84f7c5202d537251))


### Bug Fixes

* **board:** a read never waits on the snapshot writer; a running board is cheap ([#1719](https://github.com/avivsinai/agent-message-queue/issues/1719)) ([d98ef70](https://github.com/avivsinai/agent-message-queue/commit/d98ef708d85f985ca313a7d76e35025d65001ca1))
* **board:** owner mail and commands behave across project configurations ([#1714](https://github.com/avivsinai/agent-message-queue/issues/1714)) ([3c727af](https://github.com/avivsinai/agent-message-queue/commit/3c727af8218ad309682a2abbbeb2da3e1b2dfbe7))
* **route:** a request from a project nobody can reach says so ([#1709](https://github.com/avivsinai/agent-message-queue/issues/1709)) ([64569e2](https://github.com/avivsinai/agent-message-queue/commit/64569e2feb6e7c758d0e73f1cd76e6039d685884))
* **wake:** deliver Pi doorbells through the live bridge ([#1722](https://github.com/avivsinai/agent-message-queue/issues/1722)) ([93d595e](https://github.com/avivsinai/agent-message-queue/commit/93d595ea4edc5cd08ebeb0263e8b6396dbf868bd))

## [0.179.0](https://github.com/avivsinai/agent-message-queue/compare/v0.178.0...v0.179.0) (2026-11-29)


### Features

* **board:** a decision record for the owner - record and overrule; a one-way door always waits ([#1708](https://github.com/avivsinai/agent-message-queue/issues/1708)) ([6334e44](https://github.com/avivsinai/agent-message-queue/commit/6334e44db6f502721496e9ee5c06d4143e229783))
* **board:** a seat that waits on a permission prompt is shown to the owner ([#1704](https://github.com/avivsinai/agent-message-queue/issues/1704)) ([1f29262](https://github.com/avivsinai/agent-message-queue/commit/1f29262510bf368c60f9408e04ddafbae24d953a))
* **board:** a task, its pull request and its issue are one card ([#1706](https://github.com/avivsinai/agent-message-queue/issues/1706)) ([a5807c1](https://github.com/avivsinai/agent-message-queue/commit/a5807c1527f838e3181392b22f84ff201afd6ec4))
* **board:** fleet health on every view and the Floor lists the problems ([1d3478a](https://github.com/avivsinai/agent-message-queue/commit/1d3478aa521738dd07f1282f9afdc40fbb0d5ba4))
* **board:** fleet health on every view and the Floor lists the problems check finds ([#1707](https://github.com/avivsinai/agent-message-queue/issues/1707)) ([1d3478a](https://github.com/avivsinai/agent-message-queue/commit/1d3478aa521738dd07f1282f9afdc40fbb0d5ba4))
* **board:** the cost of doorbell-started turns ([#1696](https://github.com/avivsinai/agent-message-queue/issues/1696)) ([30fac11](https://github.com/avivsinai/agent-message-queue/commit/30fac11c6581c8e058c904c5c404520fe9b58ceb))


### Bug Fixes

* **board:** a seat's usage is tied to its own sessions for Codex and pi ([#1705](https://github.com/avivsinai/agent-message-queue/issues/1705)) ([861e6fb](https://github.com/avivsinai/agent-message-queue/commit/861e6fbbf7272e8cab7c48f761f896fdb25c2432))

## [0.178.0](https://github.com/avivsinai/agent-message-queue/compare/v0.177.0...v0.178.0) (2026-11-29)


### Features

* **wake:** a held doorbell rings through the waiter hook, nothing is typed ([#1702](https://github.com/avivsinai/agent-message-queue/issues/1702)) ([684de6d](https://github.com/avivsinai/agent-message-queue/commit/684de6d379de222285fc1deab03eecceeb396497))

## [0.177.0](https://github.com/avivsinai/agent-message-queue/compare/v0.176.0...v0.177.0) (2026-11-29)


### Features

* **board:** --view and --task give one short answer as text or JSON ([#1700](https://github.com/avivsinai/agent-message-queue/issues/1700)) ([cf2acbe](https://github.com/avivsinai/agent-message-queue/commit/cf2acbeca5cecc05ef2dd26179aee2ae581c7ae1))
* **wake:** a held startup is named to senders and its owner ([#1695](https://github.com/avivsinai/agent-message-queue/issues/1695)) ([7db5131](https://github.com/avivsinai/agent-message-queue/commit/7db5131701591cc28f66484630de392c94cafaa2))


### Bug Fixes

* **board:** the Floor reads work from usage and names why a seat is not measured ([#1698](https://github.com/avivsinai/agent-message-queue/issues/1698)) ([18191a8](https://github.com/avivsinai/agent-message-queue/commit/18191a86a86f606c34f4666e5f43d28d99d6ea88))
* **wake:** a held doorbell names its cause to senders and the owner ([#1699](https://github.com/avivsinai/agent-message-queue/issues/1699)) ([8f50c75](https://github.com/avivsinai/agent-message-queue/commit/8f50c757467d5d5fcc4c404a7f2a1669ee64bec4))

## [0.176.0](https://github.com/avivsinai/agent-message-queue/compare/v0.175.0...v0.176.0) (2026-11-28)


### Features

* **board:** cost says its uncertainty once, Requests are short, five views are gone ([#1692](https://github.com/avivsinai/agent-message-queue/issues/1692)) ([c278b6d](https://github.com/avivsinai/agent-message-queue/commit/c278b6d5cac5769724d1c202bb38ffc9f5ede42d))
* **board:** everything that waits on the owner is in the Inbox and counted once ([#1681](https://github.com/avivsinai/agent-message-queue/issues/1681)) ([88cf49a](https://github.com/avivsinai/agent-message-queue/commit/88cf49ababfb6afc673ac4cf5585260208deaeb5))
* **board:** retro says how long work waited on the owner ([#1693](https://github.com/avivsinai/agent-message-queue/issues/1693)) ([a0b2270](https://github.com/avivsinai/agent-message-queue/commit/a0b2270044c05c17c4cd9ccf27552ad1cd3d489f))
* **launch:** amq launch resumes retained dead tmux seats in their panes ([#1691](https://github.com/avivsinai/agent-message-queue/issues/1691)) ([f6215c8](https://github.com/avivsinai/agent-message-queue/commit/f6215c829b823d885b201158a0f04e171f9876e6))

## [0.175.0](https://github.com/avivsinai/agent-message-queue/compare/v0.174.0...v0.175.0) (2026-11-28)


### Features

* **board:** answer an owner question from the served board page ([#1684](https://github.com/avivsinai/agent-message-queue/issues/1684)) ([5b74eed](https://github.com/avivsinai/agent-message-queue/commit/5b74eed37a5721226b7e240a335bf536679092d1))
* **board:** one navigation bar in the same place on every view ([#1683](https://github.com/avivsinai/agent-message-queue/issues/1683)) ([1a120aa](https://github.com/avivsinai/agent-message-queue/commit/1a120aa3423b795505d6bae1963ee985ce52614d))
* **coop:** a user can declare a renamed program as a build of a known harness ([#1685](https://github.com/avivsinai/agent-message-queue/issues/1685)) ([f37de13](https://github.com/avivsinai/agent-message-queue/commit/f37de1320acddc461a385f4630dd846a862c338e))


### Bug Fixes

* **coop:** a Cursor seat is named on the chat that coop exec created for it ([#1687](https://github.com/avivsinai/agent-message-queue/issues/1687)) ([a9bced6](https://github.com/avivsinai/agent-message-queue/commit/a9bced6e1978c5d4cd8f1b1b0802530df3524692))
* **launch:** each Claude seat in one launch gets its own session id ([#1686](https://github.com/avivsinai/agent-message-queue/issues/1686)) ([1b72a25](https://github.com/avivsinai/agent-message-queue/commit/1b72a253b8f9c81905a7f513810094d2bf765124))

## [0.174.0](https://github.com/avivsinai/agent-message-queue/compare/v0.173.0...v0.174.0) (2026-11-28)


### Features

* **doctor:** the ops view counts unread mail that can start a turn and passive mail ([#1677](https://github.com/avivsinai/agent-message-queue/issues/1677)) ([62202ad](https://github.com/avivsinai/agent-message-queue/commit/62202ad9963ea10c037ed118e875df1b39e0d2ad))
* **drain:** --for-turn reads actionable mail in full and passive mail as a digest ([#1676](https://github.com/avivsinai/agent-message-queue/issues/1676)) ([2095b3f](https://github.com/avivsinai/agent-message-queue/commit/2095b3f34ef80a750ceed2e817d8f92d0a6e0c45))
* **send:** a reminder notice chooses wake or passive ([#1678](https://github.com/avivsinai/agent-message-queue/issues/1678)) ([5480ece](https://github.com/avivsinai/agent-message-queue/commit/5480ecebe84686f4e1ffdfb10cae95baa66f4897))


### Bug Fixes

* **wake:** a doorbell is held, not typed, while a pi turn runs and its bridge answers late ([#1679](https://github.com/avivsinai/agent-message-queue/issues/1679)) ([2f1004f](https://github.com/avivsinai/agent-message-queue/commit/2f1004fda04c44f68fe0f064d7e3c2139b6e792e))

## [0.173.0](https://github.com/avivsinai/agent-message-queue/compare/v0.172.0...v0.173.0) (2026-11-28)


### Features

* **board:** the board installs as a login service for a project ([#1671](https://github.com/avivsinai/agent-message-queue/issues/1671)) ([2ae50b6](https://github.com/avivsinai/agent-message-queue/commit/2ae50b6ada5ac8674236a56cf5b15e3eba6b9b1a))
* **board:** the owner's Inbox lists what waits on the owner, with the options of a decision ([#1667](https://github.com/avivsinai/agent-message-queue/issues/1667)) ([695e893](https://github.com/avivsinai/agent-message-queue/commit/695e8936927659502374db1f198854ab3f2f0b1a))
* **board:** the page has Inbox and Cost views and four primary destinations ([#1670](https://github.com/avivsinai/agent-message-queue/issues/1670)) ([ea552a9](https://github.com/avivsinai/agent-message-queue/commit/ea552a9fc22869ff6812eeb08b468ffe8afd6979))
* **board:** usage is counted per model and priced at list prices ([#1666](https://github.com/avivsinai/agent-message-queue/issues/1666)) ([6264af4](https://github.com/avivsinai/agent-message-queue/commit/6264af40da128c58ee9b7a6fc53229f1af11e675))
* **remote:** a link revoke names the grant it ends ([#1672](https://github.com/avivsinai/agent-message-queue/issues/1672)) ([5014abe](https://github.com/avivsinai/agent-message-queue/commit/5014abe87e6629ab24aebcda9db80e1e53d05b8a))


### Bug Fixes

* **board:** seat states use the seat's own mail activity, for every harness ([#1668](https://github.com/avivsinai/agent-message-queue/issues/1668)) ([debaf02](https://github.com/avivsinai/agent-message-queue/commit/debaf0249fb6f4ee045bd64e604680bdc02c22aa))
* **board:** the page header, coverage notice and view headings are consistent ([#1665](https://github.com/avivsinai/agent-message-queue/issues/1665)) ([dcba070](https://github.com/avivsinai/agent-message-queue/commit/dcba070ab827439b06da82410989bdae160a4574))
* **wake:** a peer doorbell is cancelled when its mail was drained before dispatch ([#1674](https://github.com/avivsinai/agent-message-queue/issues/1674)) ([593097d](https://github.com/avivsinai/agent-message-queue/commit/593097db7cf77101fa56f063ccec9e02087853e5))

## [0.172.0](https://github.com/avivsinai/agent-message-queue/compare/v0.171.1...v0.172.0) (2026-11-27)


### Features

* **init:** add --add for incremental agent registration ([#1619](https://github.com/avivsinai/agent-message-queue/issues/1619)) ([90d4489](https://github.com/avivsinai/agent-message-queue/commit/90d448983338514a1b58338f07d7cc23e5481717))
* **wake:** passive notifications that never start a turn ([#1662](https://github.com/avivsinai/agent-message-queue/issues/1662)) ([f68131c](https://github.com/avivsinai/agent-message-queue/commit/f68131c0e41560843974c563573b1fef9c572b5d))


### Bug Fixes

* **board:** a watch pass gives GitHub the source deadline, not the one-shot two seconds ([#1653](https://github.com/avivsinai/agent-message-queue/issues/1653)) ([7043f97](https://github.com/avivsinai/agent-message-queue/commit/7043f97ce7ff21834504f0e215d52b6119f68641))
* **coop:** honor Cursor's configured chat store ([#1657](https://github.com/avivsinai/agent-message-queue/issues/1657)) ([18b74e6](https://github.com/avivsinai/agent-message-queue/commit/18b74e618bb070fc2bb82a1ba38981cd69e825f2))


### Dependencies

* bump actions/create-github-app-token from 3.3.0 to 3.4.0 ([#1659](https://github.com/avivsinai/agent-message-queue/issues/1659)) ([e7cb19c](https://github.com/avivsinai/agent-message-queue/commit/e7cb19cb1e67516a81670a130eee6296ce6f560f))
* bump actions/setup-go from 7.0.0 to 7.1.0 ([#1658](https://github.com/avivsinai/agent-message-queue/issues/1658)) ([006ccd9](https://github.com/avivsinai/agent-message-queue/commit/006ccd9a8293f816b7d51770ccd57ecdc7284935))

## [0.171.1](https://github.com/avivsinai/agent-message-queue/compare/v0.171.0...v0.171.1) (2026-11-25)


### Bug Fixes

* **board:** the near-cap line prints short numbers, and a refused config is reported once ([#1651](https://github.com/avivsinai/agent-message-queue/issues/1651)) ([c84b674](https://github.com/avivsinai/agent-message-queue/commit/c84b674863b6839e1a3d619b712845ee1392e932))

## [0.171.0](https://github.com/avivsinai/agent-message-queue/compare/v0.170.5...v0.171.0) (2026-11-25)


### Features

* **board:** an account near its spending cap is a floor problem ([#1647](https://github.com/avivsinai/agent-message-queue/issues/1647)) ([a3c6a05](https://github.com/avivsinai/agent-message-queue/commit/a3c6a055f7b0dff687035db9ab53abd44685c06a))
* **board:** each seat shows the context size of its latest response and its cache-read share ([#1648](https://github.com/avivsinai/agent-message-queue/issues/1648)) ([e464653](https://github.com/avivsinai/agent-message-queue/commit/e464653dd28430ce917199d68035622a32c66144))


### Bug Fixes

* **board:** sync --watch survives a failed pass and sends floor notices ([#1649](https://github.com/avivsinai/agent-message-queue/issues/1649)) ([390e981](https://github.com/avivsinai/agent-message-queue/commit/390e9817e1f4ca9ab154df2978824064d4dcd52f))

## [0.170.5](https://github.com/avivsinai/agent-message-queue/compare/v0.170.4...v0.170.5) (2026-11-25)


### Bug Fixes

* **board:** an old snapshot, a failed source and an old note are shown as what they are ([#1645](https://github.com/avivsinai/agent-message-queue/issues/1645)) ([57db196](https://github.com/avivsinai/agent-message-queue/commit/57db196d0a97423515bb481427bf44a65f36da6a))
* **remote:** a refused Claude Code turn ends its link task, and a continued one completes it ([#1644](https://github.com/avivsinai/agent-message-queue/issues/1644)) ([bae00a5](https://github.com/avivsinai/agent-message-queue/commit/bae00a51461d054a9107898eaad6d68e638e65cc))

## [0.170.4](https://github.com/avivsinai/agent-message-queue/compare/v0.170.3...v0.170.4) (2026-11-25)


### Bug Fixes

* **remote:** a link task settles when its Claude Code process is gone ([#1642](https://github.com/avivsinai/agent-message-queue/issues/1642)) ([23ea864](https://github.com/avivsinai/agent-message-queue/commit/23ea864a62e3bb86ea4aaca64e92711c4340f209))
* **remote:** a session grant ends when its session changed, and link status says when it serves no task ([#1641](https://github.com/avivsinai/agent-message-queue/issues/1641)) ([f9195c2](https://github.com/avivsinai/agent-message-queue/commit/f9195c220be273e92bf70bb4d9a865ca648bb590))

## [0.170.3](https://github.com/avivsinai/agent-message-queue/compare/v0.170.2...v0.170.3) (2026-11-24)


### Bug Fixes

* **remote:** a Codex command dialog that names the local environment reaches the link ([#1639](https://github.com/avivsinai/agent-message-queue/issues/1639)) ([1a4ebae](https://github.com/avivsinai/agent-message-queue/commit/1a4ebae5d6d1a16acdce2cb90e6c58b23a91ab67))

## [0.170.2](https://github.com/avivsinai/agent-message-queue/compare/v0.170.1...v0.170.2) (2026-11-24)


### Bug Fixes

* **pi:** a link session grant for a pi session survives the session's first task ([#1636](https://github.com/avivsinai/agent-message-queue/issues/1636)) ([2f40e96](https://github.com/avivsinai/agent-message-queue/commit/2f40e96247b157e40f984815b0f574670a66a2e4))
* **remote:** a Codex permission dialog of a link task reaches the linked server ([#1634](https://github.com/avivsinai/agent-message-queue/issues/1634)) ([a0ece54](https://github.com/avivsinai/agent-message-queue/commit/a0ece54f289beffb8c5aa2feee1d694bf60e5cbd))
* **remote:** stop up when the endpoint socket path is too long ([7d53adf](https://github.com/avivsinai/agent-message-queue/commit/7d53adff7e3e3dfb55f018d55b13edad2db66ec6))
* **wake:** coop exec and doctor recover stale wake locks after a restart ([#1635](https://github.com/avivsinai/agent-message-queue/issues/1635)) ([afb0de4](https://github.com/avivsinai/agent-message-queue/commit/afb0de46e876801c71001059ab2d84f3e99306f0))

## [0.170.1](https://github.com/avivsinai/agent-message-queue/compare/v0.170.0...v0.170.1) (2026-11-24)


### Bug Fixes

* **remote:** attach reports the approvals policy of a link share ([c426c38](https://github.com/avivsinai/agent-message-queue/commit/c426c3863a32ff50f9e97dc5d5db1f7182b2d1a8))

## [0.170.0](https://github.com/avivsinai/agent-message-queue/compare/v0.169.0...v0.170.0) (2026-11-24)


### Features

* **wake:** a pi seat gets its doorbell through the pi extension, with no keystroke ([be5b5df](https://github.com/avivsinai/agent-message-queue/commit/be5b5df79d196d6ba0f73dc8800d59b30faf9d94))

## [0.169.0](https://github.com/avivsinai/agent-message-queue/compare/v0.168.3...v0.169.0) (2026-11-23)


### Features

* **codex:** show complete command approvals on linked tasks ([62eb379](https://github.com/avivsinai/agent-message-queue/commit/62eb379375f7ef660629ac641ecd8c99a1e38278))
* **remote:** a link sees its task's permission dialogs ([af6ff8f](https://github.com/avivsinai/agent-message-queue/commit/af6ff8f288d161ee7f756a36e2c9eaa0356fbe51))
* **remote:** a linked server answers a permission dialog with a passkey-signed choice ([#1625](https://github.com/avivsinai/agent-message-queue/issues/1625)) ([b30f3eb](https://github.com/avivsinai/agent-message-queue/commit/b30f3ebe952b387aee1c419e988647b9ed87d169))


### Bug Fixes

* **remote:** a pinned link dialog settles while its record is uncertain ([af6ff8f](https://github.com/avivsinai/agent-message-queue/commit/af6ff8f288d161ee7f756a36e2c9eaa0356fbe51))
* **remote:** settle a resolution the horizon's present-read sees ([af6ff8f](https://github.com/avivsinai/agent-message-queue/commit/af6ff8f288d161ee7f756a36e2c9eaa0356fbe51))

## [0.168.3](https://github.com/avivsinai/agent-message-queue/compare/v0.168.2...v0.168.3) (2026-11-23)


### Features

* **link:** verify passkey-signed dialog answer frames ([5a78bf9](https://github.com/avivsinai/agent-message-queue/commit/5a78bf99790aa6bd33204c30bde682a4408fcb3d))


### Bug Fixes

* **launch:** preserve tmux resource identities across locales ([6fb531f](https://github.com/avivsinai/agent-message-queue/commit/6fb531fc2b6ca60b1b7d8a2387444c5fa260a5b9))

## [0.168.2](https://github.com/avivsinai/agent-message-queue/compare/v0.168.1...v0.168.2) (2026-11-23)


### Bug Fixes

* **remote:** an approving reaction picks the narrowest allow choice ([9c8bf32](https://github.com/avivsinai/agent-message-queue/commit/9c8bf322de6e55e79677144e7ac4015ce01a8a4d))

## [0.168.1](https://github.com/avivsinai/agent-message-queue/compare/v0.168.0...v0.168.1) (2026-11-23)


### Bug Fixes

* **followup:** a news clock ends when the recipient sends any later message ([2733546](https://github.com/avivsinai/agent-message-queue/commit/27335469061b675c7cc4aea48930fd8e687d79cd))

## [0.168.0](https://github.com/avivsinai/agent-message-queue/compare/v0.167.0...v0.168.0) (2026-11-23)


### Features

* **board:** each new floor problem is sent once to the lead and an alternate ([f272f67](https://github.com/avivsinai/agent-message-queue/commit/f272f678405ca4f7b7f8582fa2bcd175ade8bc50))
* **wake:** record the input guard decision on doorbell results ([b1debde](https://github.com/avivsinai/agent-message-queue/commit/b1debde47b854ce3681d8c9d6e8fa9540f82bbdf))

## [0.167.0](https://github.com/avivsinai/agent-message-queue/compare/v0.166.0...v0.167.0) (2026-11-23)


### Features

* **cli:** one command hands a candidate to a reviewer and tells the requester ([b763876](https://github.com/avivsinai/agent-message-queue/commit/b763876e4016c06bf9a2d8ea8a5a637987449ff5))
* **followup:** one notice when a recipient sends nothing about a request ([2036796](https://github.com/avivsinai/agent-message-queue/commit/20367966889a7e04f288fd30311ede440042af16))


### Bug Fixes

* **fsq:** mailbox directories are never created through a link ([200839a](https://github.com/avivsinai/agent-message-queue/commit/200839a6556dcadf6d6d9e04327f5fe332234fc2))
* **remote:** a queued Claude prompt that holds an image is read ([5960bce](https://github.com/avivsinai/agent-message-queue/commit/5960bceb0329010a5f85a54c1e0b7a80f6f20d43))

## [0.166.0](https://github.com/avivsinai/agent-message-queue/compare/v0.165.0...v0.166.0) (2026-11-23)


### Features

* **remote:** a Claude Code session takes a link session grant through its prompt hook ([#1599](https://github.com/avivsinai/agent-message-queue/issues/1599)) ([fa82e8c](https://github.com/avivsinai/agent-message-queue/commit/fa82e8cbb6f445bf236c43bf1b2a7d6eddc12f01))

## [0.165.0](https://github.com/avivsinai/agent-message-queue/compare/v0.164.0...v0.165.0) (2026-11-23)


### Features

* **coop:** an attended Codex seat sees waiting mail at a turn end ([fb0cfda](https://github.com/avivsinai/agent-message-queue/commit/fb0cfdacc99763eaef3bb5374109d23d4b1bbd4a))
* **pi:** a pi terminal session takes a link session grant behind a typed yes ([0fb2b22](https://github.com/avivsinai/agent-message-queue/commit/0fb2b220ed18737767f0987834b99124e6fa1d9e))


### Bug Fixes

* **pi:** a remote request that the person aborts ends cancelled ([dd7dab2](https://github.com/avivsinai/agent-message-queue/commit/dd7dab2eb86df0f9314e586eef0b997c2e7e8037))
* **wake:** a wake creates its agent mailbox directories at start ([6f21152](https://github.com/avivsinai/agent-message-queue/commit/6f211526643317df08248872f8d0d1f1991912f5))
* **wake:** an unstable wake check never reports a valid live wake ([23d2dad](https://github.com/avivsinai/agent-message-queue/commit/23d2dadda304a24bb4adbedba3cc0473a5a4e1a8))

## [0.164.0](https://github.com/avivsinai/agent-message-queue/compare/v0.163.0...v0.164.0) (2026-11-23)


### Bug Fixes

* **cli:** a command that acts as another handle than its shell says so ([4959d95](https://github.com/avivsinai/agent-message-queue/commit/4959d9501793f2053a454d7c03ec1ce7370a5e6c))

## [0.163.0](https://github.com/avivsinai/agent-message-queue/compare/v0.162.0...v0.163.0) (2026-11-23)


### Features

* **remote:** a link sends tasks under one signed session grant ([#1594](https://github.com/avivsinai/agent-message-queue/issues/1594)) ([e483de0](https://github.com/avivsinai/agent-message-queue/commit/e483de05bcf4a1edba8ff07d6c7f193a4c432fff))

## [0.162.0](https://github.com/avivsinai/agent-message-queue/compare/v0.161.0...v0.162.0) (2026-11-23)


### Features

* **wake:** an attended seat is never typed into ([#1586](https://github.com/avivsinai/agent-message-queue/issues/1586)) ([428089b](https://github.com/avivsinai/agent-message-queue/commit/428089b9a5be9bdb23047285659cb873d67c7ac9))
* **wake:** Claude Code's own hook rings a terminal seat ([#1588](https://github.com/avivsinai/agent-message-queue/issues/1588)) ([e9fdb6b](https://github.com/avivsinai/agent-message-queue/commit/e9fdb6b540bfe8638b84aff7c4dcc77351d9e0d9))

## [0.161.0](https://github.com/avivsinai/agent-message-queue/compare/v0.160.0...v0.161.0) (2026-11-22)


### Features

* **coop:** the Codex prompt hook tells the model about waiting mail ([#1585](https://github.com/avivsinai/agent-message-queue/issues/1585)) ([5b07676](https://github.com/avivsinai/agent-message-queue/commit/5b07676b1755ac2d79d9b9be1489cdc41ba25451))
* **coop:** the wait hook waits on file events ([#1587](https://github.com/avivsinai/agent-message-queue/issues/1587)) ([5a8a3fa](https://github.com/avivsinai/agent-message-queue/commit/5a8a3fa31b4a1eece10b84f8784e21a6d56c4854))
* **remote:** a link can send the same signed task again after a busy refusal ([#1590](https://github.com/avivsinai/agent-message-queue/issues/1590)) ([8165f76](https://github.com/avivsinai/agent-message-queue/commit/8165f7698f6a82a6ac4a062cc156e32cbac96e21))


### Dependencies

* bump golang.org/x/crypto from 0.58.0 to 0.59.0 ([#1569](https://github.com/avivsinai/agent-message-queue/issues/1569)) ([af4d716](https://github.com/avivsinai/agent-message-queue/commit/af4d71687ae7c55b7d93eaf3b7a34e27c924c34e))
* bump golang.org/x/sys from 0.49.0 to 0.50.0 ([#1567](https://github.com/avivsinai/agent-message-queue/issues/1567)) ([2a8ca5b](https://github.com/avivsinai/agent-message-queue/commit/2a8ca5b209e9fbd5a1e67c385a84c220d668efd9))
* bump golang.org/x/term from 0.47.0 to 0.48.0 ([#1568](https://github.com/avivsinai/agent-message-queue/issues/1568)) ([630c9b0](https://github.com/avivsinai/agent-message-queue/commit/630c9b05d848548b2242be5fb5d37a7aa6e92f9c))

## [0.160.0](https://github.com/avivsinai/agent-message-queue/compare/v0.159.2...v0.160.0) (2026-11-21)


### Features

* **wake:** the input guard knows a Cursor CLI submit ([f1e5dc8](https://github.com/avivsinai/agent-message-queue/commit/f1e5dc8dbd38d6d7d79ab5379b46baa0562168d9))


### Bug Fixes

* **wake:** leave a pending owner command alone when the peer inbox drains ([15e6faa](https://github.com/avivsinai/agent-message-queue/commit/15e6faaeaf9f0b6c8bf817644394f6e7d05ff405))

## [0.159.2](https://github.com/avivsinai/agent-message-queue/compare/v0.159.1...v0.159.2) (2026-11-21)


### Bug Fixes

* **wake:** send every Enter with the wake's own text when the input guard is on ([8900b5e](https://github.com/avivsinai/agent-message-queue/commit/8900b5e4d7944f3c865ff857a020d9bb85d992fb))

## [0.159.1](https://github.com/avivsinai/agent-message-queue/compare/v0.159.0...v0.159.1) (2026-11-21)


### Features

* **coop:** tell Claude Code about waiting mail when the user submits a prompt ([#1576](https://github.com/avivsinai/agent-message-queue/issues/1576)) ([b97d678](https://github.com/avivsinai/agent-message-queue/commit/b97d67860f5ec75bbd582a2efa1e49110f0e67e5))


### Bug Fixes

* **wake:** make the input guard opt-in, off by default ([4db0677](https://github.com/avivsinai/agent-message-queue/commit/4db0677512c9d73f6667c06c961841dadaaa16a5))
* **wake:** pass the harness config directory to the wake ([7df533e](https://github.com/avivsinai/agent-message-queue/commit/7df533e5966567009411a1d6e05c6791c79c8fce))
* **wake:** pass the harness config directory to the wake ([#1575](https://github.com/avivsinai/agent-message-queue/issues/1575)) ([7df533e](https://github.com/avivsinai/agent-message-queue/commit/7df533e5966567009411a1d6e05c6791c79c8fce))
* **wake:** record the wake's own read after the reader returns ([4db0677](https://github.com/avivsinai/agent-message-queue/commit/4db0677512c9d73f6667c06c961841dadaaa16a5))

## [0.159.0](https://github.com/avivsinai/agent-message-queue/compare/v0.158.0...v0.159.0) (2026-11-21)


### Features

* **wake:** guard a plain seat's prompt by the wake's own writes ([28d4f1b](https://github.com/avivsinai/agent-message-queue/commit/28d4f1b095a8fb94f6f4007ccf45c825788da94e))
* **wake:** guard a plain seat's prompt by the wake's own writes ([#1573](https://github.com/avivsinai/agent-message-queue/issues/1573)) ([28d4f1b](https://github.com/avivsinai/agent-message-queue/commit/28d4f1b095a8fb94f6f4007ccf45c825788da94e))
* **wake:** type the doorbell only into an editor that took no input ([4f024ce](https://github.com/avivsinai/agent-message-queue/commit/4f024ce4c2cdb47fa6f322483d54516d400c2712))
* **wake:** type the doorbell only into an editor that took no input since the last submit ([#1572](https://github.com/avivsinai/agent-message-queue/issues/1572)) ([4f024ce](https://github.com/avivsinai/agent-message-queue/commit/4f024ce4c2cdb47fa6f322483d54516d400c2712))

## [0.158.0](https://github.com/avivsinai/agent-message-queue/compare/v0.157.0...v0.158.0) (2026-11-20)


### Bug Fixes

* **remote:** give a session one owner channel when a link share adds a binding ([#1570](https://github.com/avivsinai/agent-message-queue/issues/1570)) ([61934cb](https://github.com/avivsinai/agent-message-queue/commit/61934cbeaa12ce3d6729c02848651ab6be3f2b51))

## [0.157.0](https://github.com/avivsinai/agent-message-queue/compare/v0.156.0...v0.157.0) (2026-11-19)


### Features

* **remote:** bindings shows a session's open approval dialog ([#1564](https://github.com/avivsinai/agent-message-queue/issues/1564)) ([75004cf](https://github.com/avivsinai/agent-message-queue/commit/75004cfa41721c0c91735eecf4137897fec52e37))


### Bug Fixes

* **doctor:** name an installed skill that is older than the binary ([#1565](https://github.com/avivsinai/agent-message-queue/issues/1565)) ([f69a910](https://github.com/avivsinai/agent-message-queue/commit/f69a910ac451d7e1713c7f37a1fe15cdd1d5a4c0))

## [0.156.0](https://github.com/avivsinai/agent-message-queue/compare/v0.155.0...v0.156.0) (2026-11-19)


### Features

* **remote:** doctor names the channels an earlier machine agent key left ([#1562](https://github.com/avivsinai/agent-message-queue/issues/1562)) ([2ce33fe](https://github.com/avivsinai/agent-message-queue/commit/2ce33fe73f5c5fe8d3fa0f5f547db857a0699740))


### Bug Fixes

* **remote:** the machine agent names the cause when its relay does not answer ([#1560](https://github.com/avivsinai/agent-message-queue/issues/1560)) ([fb38be3](https://github.com/avivsinai/agent-message-queue/commit/fb38be330de60ea0657b79189eb0cfb7505e4766))

## [0.155.0](https://github.com/avivsinai/agent-message-queue/compare/v0.154.1...v0.155.0) (2026-11-19)


### Features

* **remote:** a request to the owner shows in the session's Buzz channel ([#1555](https://github.com/avivsinai/agent-message-queue/issues/1555)) ([3e1a5da](https://github.com/avivsinai/agent-message-queue/commit/3e1a5da51fb87fc05b16e4147706ea27526cd856))
* **remote:** amq-remote dialogs prints what approval dialogs cost each session ([#1557](https://github.com/avivsinai/agent-message-queue/issues/1557)) ([f365d22](https://github.com/avivsinai/agent-message-queue/commit/f365d22efe3b249aa8f9d16831861134f2caef68))


### Bug Fixes

* **remote:** service install reports started only when it saw the job run ([#1556](https://github.com/avivsinai/agent-message-queue/issues/1556)) ([50fedc8](https://github.com/avivsinai/agent-message-queue/commit/50fedc8c17297a14b11dfdae059519514af23922))

## [0.154.1](https://github.com/avivsinai/agent-message-queue/compare/v0.154.0...v0.154.1) (2026-11-18)


### Bug Fixes

* **board:** a request older than the obligation max age is expired on the board too ([#1551](https://github.com/avivsinai/agent-message-queue/issues/1551)) ([9c51d86](https://github.com/avivsinai/agent-message-queue/commit/9c51d86c9fabec863a2085091d62b8d0a3d28d04))
* **remote:** the endpoint reads a server's link info again at each connect ([#1553](https://github.com/avivsinai/agent-message-queue/issues/1553)) ([304c771](https://github.com/avivsinai/agent-message-queue/commit/304c771f57d9aba3fbb4cf8d87f96ddebc03cafc))

## [0.154.0](https://github.com/avivsinai/agent-message-queue/compare/v0.153.2...v0.154.0) (2026-11-18)


### Features

* **board:** amq-board check lists floor problems ([#1544](https://github.com/avivsinai/agent-message-queue/issues/1544)) ([26773d1](https://github.com/avivsinai/agent-message-queue/commit/26773d1b54ee67d52532d9da260607dafb0e2e7e))
* **board:** amq-board retro prints the measured history of requests ([#1546](https://github.com/avivsinai/agent-message-queue/issues/1546)) ([d96d96b](https://github.com/avivsinai/agent-message-queue/commit/d96d96b2dc8e3134c161d843822831244100d9e3))
* **board:** owner questions and requests show their reply time; amq-lead skill ([#1548](https://github.com/avivsinai/agent-message-queue/issues/1548)) ([3e48a00](https://github.com/avivsinai/agent-message-queue/commit/3e48a001db6eedccb5ba5fe04c404d8c0fe08b76))
* **cli:** a drained request says how to close it; a follow-up on a request is a completion clock ([#1549](https://github.com/avivsinai/agent-message-queue/issues/1549)) ([9f50f25](https://github.com/avivsinai/agent-message-queue/commit/9f50f25f33e01f3c8bcde0054e563f0a6b65248e))
* **remote:** link tool calls name their session ([#1543](https://github.com/avivsinai/agent-message-queue/issues/1543)) ([1be8798](https://github.com/avivsinai/agent-message-queue/commit/1be8798eeed1407ce8ef948a4b1f422c90325b44))
* **send:** a request with a follow-up shows its reply time to the recipient ([#1545](https://github.com/avivsinai/agent-message-queue/issues/1545)) ([fb12bd7](https://github.com/avivsinai/agent-message-queue/commit/fb12bd77aee5040d74f9f5fb68506184b6e4b624))
* **session:** a pi seat's live bridge names its conversation ([#1547](https://github.com/avivsinai/agent-message-queue/issues/1547)) ([833b332](https://github.com/avivsinai/agent-message-queue/commit/833b332b4c576875a5a246585a66e7579e80d584))

## [0.153.2](https://github.com/avivsinai/agent-message-queue/compare/v0.153.1...v0.153.2) (2026-11-17)


### Bug Fixes

* **remote:** detach by name removes the entry of every ended session ([#1539](https://github.com/avivsinai/agent-message-queue/issues/1539)) ([1169286](https://github.com/avivsinai/agent-message-queue/commit/11692860e23384054f0c7f02379fd70ac55d17a2))

## [0.153.1](https://github.com/avivsinai/agent-message-queue/compare/v0.153.0...v0.153.1) (2026-11-17)


### Bug Fixes

* **remote:** a native target's manifest entry ends with its session ([#1535](https://github.com/avivsinai/agent-message-queue/issues/1535)) ([713f3a6](https://github.com/avivsinai/agent-message-queue/commit/713f3a6f3c09867999fde203542b638b2522bf4c))

## [0.153.0](https://github.com/avivsinai/agent-message-queue/compare/v0.152.0...v0.153.0) (2026-11-17)


### Features

* **remote:** doctor notes an endpoint that runs another version ([#1533](https://github.com/avivsinai/agent-message-queue/issues/1533)) ([0719986](https://github.com/avivsinai/agent-message-queue/commit/07199860c8345d5472edcc8a7f557027de1929f8))
* **remote:** the machine agent engine has one transport ([#1532](https://github.com/avivsinai/agent-message-queue/issues/1532)) ([8a37c06](https://github.com/avivsinai/agent-message-queue/commit/8a37c06019c8d70acfbf0c4654f9b975aa462651))

## [0.152.0](https://github.com/avivsinai/agent-message-queue/compare/v0.151.0...v0.152.0) (2026-11-16)


### Features

* **remote:** the machine agent has one setup path ([#1530](https://github.com/avivsinai/agent-message-queue/issues/1530)) ([ee91d43](https://github.com/avivsinai/agent-message-queue/commit/ee91d43010744a8d5e19ca8c203454eb3e8e7e87))

## [0.151.0](https://github.com/avivsinai/agent-message-queue/compare/v0.150.0...v0.151.0) (2026-11-16)


### Features

* **remote:** a channel the owner archived or left is suspended ([#1528](https://github.com/avivsinai/agent-message-queue/issues/1528)) ([57ad3d4](https://github.com/avivsinai/agent-message-queue/commit/57ad3d451c73a1d0c9c07fb2fed10e20420f60c3))
* **remote:** the machine agent prunes its outbox ([#1527](https://github.com/avivsinai/agent-message-queue/issues/1527)) ([65e1f54](https://github.com/avivsinai/agent-message-queue/commit/65e1f54ccc5b3ac9f85721b1ca6905ef55c0913c))

## [0.150.0](https://github.com/avivsinai/agent-message-queue/compare/v0.149.1...v0.150.0) (2026-11-16)


### Features

* **amq-remote:** the machine agent runs with no Buzz desktop app ([#1506](https://github.com/avivsinai/agent-message-queue/issues/1506)) ([924dbd2](https://github.com/avivsinai/agent-message-queue/commit/924dbd2d5411a1405508c5f6380cbeb72f362641))

## [0.149.1](https://github.com/avivsinai/agent-message-queue/compare/v0.149.0...v0.149.1) (2026-11-16)


### Bug Fixes

* **remote:** detach --name drops a link share entry that has no binding ([#1524](https://github.com/avivsinai/agent-message-queue/issues/1524)) ([e3a497d](https://github.com/avivsinai/agent-message-queue/commit/e3a497d6b4cfe99e410f4050b12b26800b32fbfd))

## [0.149.0](https://github.com/avivsinai/agent-message-queue/compare/v0.148.0...v0.149.0) (2026-11-15)


### Features

* **launch:** a Codex seat with sandbox and approval pins runs on the daemon ([#1522](https://github.com/avivsinai/agent-message-queue/issues/1522)) ([2f9a59a](https://github.com/avivsinai/agent-message-queue/commit/2f9a59a3a0bacdcae0181f9a77acf4d8ba8a789e))


### Bug Fixes

* **remote:** doctor notes an approval hook that AMQ's hook holds back ([#1521](https://github.com/avivsinai/agent-message-queue/issues/1521)) ([cc9b752](https://github.com/avivsinai/agent-message-queue/commit/cc9b7521624926dd9b34db29acbfe205660a2e3e))

## [0.148.0](https://github.com/avivsinai/agent-message-queue/compare/v0.147.1...v0.148.0) (2026-11-15)


### Features

* **remote:** a Claude question shows its choices in Buzz ([#1518](https://github.com/avivsinai/agent-message-queue/issues/1518)) ([84d045b](https://github.com/avivsinai/agent-message-queue/commit/84d045bc5e4f4b60ef20360b627335c310d75619))
* **remote:** a link share comes back when its session returns ([87e2d2e](https://github.com/avivsinai/agent-message-queue/commit/87e2d2e900da0a576e976cf3c8c2b6e69810b584))
* **remote:** a link share comes back when its session returns ([#1517](https://github.com/avivsinai/agent-message-queue/issues/1517)) ([87e2d2e](https://github.com/avivsinai/agent-message-queue/commit/87e2d2e900da0a576e976cf3c8c2b6e69810b584))


### Bug Fixes

* **wake:** a readiness refusal names why the wake lock is not confirmed ([#1520](https://github.com/avivsinai/agent-message-queue/issues/1520)) ([a3ed4c5](https://github.com/avivsinai/agent-message-queue/commit/a3ed4c5df6cda1cedbb185e8892214d8f55cb469))
* **wake:** the claude-native injector works with a custom CLAUDE_CONFIG_DIR ([#1516](https://github.com/avivsinai/agent-message-queue/issues/1516)) ([c1c2985](https://github.com/avivsinai/agent-message-queue/commit/c1c29853f90b7f2274b554fe4cf85bfc065e2fc5))

## [0.147.1](https://github.com/avivsinai/agent-message-queue/compare/v0.147.0...v0.147.1) (2026-11-15)


### Bug Fixes

* **relay:** a subscription asked again after a close stays open ([f67d4d4](https://github.com/avivsinai/agent-message-queue/commit/f67d4d4d47b18f86f44aaa36047a60964cc2150d))
* **remote:** a Claude dialog stays open in Buzz until it is answered ([f67d4d4](https://github.com/avivsinai/agent-message-queue/commit/f67d4d4d47b18f86f44aaa36047a60964cc2150d))

## [0.147.0](https://github.com/avivsinai/agent-message-queue/compare/v0.146.1...v0.147.0) (2026-11-15)


### Features

* **remote:** one link shares the sessions of every project ([#1511](https://github.com/avivsinai/agent-message-queue/issues/1511)) ([d01e628](https://github.com/avivsinai/agent-message-queue/commit/d01e62863cdc5a672eff2f37bc7a834e98103109))


### Bug Fixes

* **launch:** a Codex seat with sandbox or approval options starts while a daemon runs ([#1512](https://github.com/avivsinai/agent-message-queue/issues/1512)) ([09f439a](https://github.com/avivsinai/agent-message-queue/commit/09f439a36baa4170239f8109eb1839aea9965b28))

## [0.146.1](https://github.com/avivsinai/agent-message-queue/compare/v0.146.0...v0.146.1) (2026-11-15)


### Bug Fixes

* **thread:** settle selects only the caller's own requests ([#1509](https://github.com/avivsinai/agent-message-queue/issues/1509)) ([cffe10a](https://github.com/avivsinai/agent-message-queue/commit/cffe10a09995dffb8cd48a74f3e493ff2f5822f3))

## [0.146.0](https://github.com/avivsinai/agent-message-queue/compare/v0.145.2...v0.146.0) (2026-11-15)


### Features

* **thread:** a requester settles its old requests in one step ([#1507](https://github.com/avivsinai/agent-message-queue/issues/1507)) ([dcfbd87](https://github.com/avivsinai/agent-message-queue/commit/dcfbd87a8328796bce28e2798b5bd6a9d4b03874))


### Bug Fixes

* **fsq:** a refused claim names the step and the path ([#1505](https://github.com/avivsinai/agent-message-queue/issues/1505)) ([822c8b9](https://github.com/avivsinai/agent-message-queue/commit/822c8b9f563cf703dc2eb5266ca3c20705571de0))

## [0.145.2](https://github.com/avivsinai/agent-message-queue/compare/v0.145.1...v0.145.2) (2026-11-15)


### Bug Fixes

* **launch:** a managed Codex seat binds a daemon whose release differs from the CLI ([#1503](https://github.com/avivsinai/agent-message-queue/issues/1503)) ([9b1264b](https://github.com/avivsinai/agent-message-queue/commit/9b1264b9698405c44e474231363220b80647a616))

## [0.145.1](https://github.com/avivsinai/agent-message-queue/compare/v0.145.0...v0.145.1) (2026-11-15)


### Bug Fixes

* **wake:** the claude-native wake works on Claude Code from 2.1.311 ([#1501](https://github.com/avivsinai/agent-message-queue/issues/1501)) ([c336376](https://github.com/avivsinai/agent-message-queue/commit/c336376abfd5601b167d413e77d91cf2a166e898))

## [0.145.0](https://github.com/avivsinai/agent-message-queue/compare/v0.144.0...v0.145.0) (2026-11-14)


### Features

* **launch:** a sandboxed Codex seat can write its session's mailboxes ([#1496](https://github.com/avivsinai/agent-message-queue/issues/1496)) ([4cfacbd](https://github.com/avivsinai/agent-message-queue/commit/4cfacbddd7cc187a46ef3dcc469cd3f9cba0f8c6))

## [0.144.0](https://github.com/avivsinai/agent-message-queue/compare/v0.143.3...v0.144.0) (2026-11-14)


### Features

* **send:** a sender is told when a request gets no reply in time ([#1490](https://github.com/avivsinai/agent-message-queue/issues/1490)) ([6d73a30](https://github.com/avivsinai/agent-message-queue/commit/6d73a30dc56fc95d17595654386d8c3ce9198862))


### Bug Fixes

* **launch:** a managed Codex seat uses the shared daemon on any Codex from 0.167.0 ([#1493](https://github.com/avivsinai/agent-message-queue/issues/1493)) ([e19b63d](https://github.com/avivsinai/agent-message-queue/commit/e19b63d32c30ff40a4a1bf6ccd36aab9d997ff56))

## [0.143.3](https://github.com/avivsinai/agent-message-queue/compare/v0.143.2...v0.143.3) (2026-11-14)


### Bug Fixes

* **remote:** a write the relay refused is never recorded as sent ([#1488](https://github.com/avivsinai/agent-message-queue/issues/1488)) ([c7fb6e0](https://github.com/avivsinai/agent-message-queue/commit/c7fb6e0cc1d216c7478ec033fa1dd2ed078125c0))

## [0.143.2](https://github.com/avivsinai/agent-message-queue/compare/v0.143.1...v0.143.2) (2026-11-14)


### Bug Fixes

* **remote:** the machine agent runs only a file named exactly buzz ([e4dea70](https://github.com/avivsinai/agent-message-queue/commit/e4dea70dd835399d66ba1c88673b6b3e56f616e8))
* **remote:** the machine agent runs only a file named exactly buzz ([#1486](https://github.com/avivsinai/agent-message-queue/issues/1486)) ([e4dea70](https://github.com/avivsinai/agent-message-queue/commit/e4dea70dd835399d66ba1c88673b6b3e56f616e8))

## [0.143.1](https://github.com/avivsinai/agent-message-queue/compare/v0.143.0...v0.143.1) (2026-11-14)


### Bug Fixes

* **release:** a re-run publish no longer blocks the next release ([#1484](https://github.com/avivsinai/agent-message-queue/issues/1484)) ([4878009](https://github.com/avivsinai/agent-message-queue/commit/4878009702dfbde80b86a625537b7a59c1a93a86))
* **remote:** a session gets its channel back when the archive never ran ([#1483](https://github.com/avivsinai/agent-message-queue/issues/1483)) ([a9dfaff](https://github.com/avivsinai/agent-message-queue/commit/a9dfaff111453b5403eb1a92bd25ab7fefdc9ea8))

## [0.143.0](https://github.com/avivsinai/agent-message-queue/compare/v0.142.2...v0.143.0) (2026-11-13)


### Features

* **coop:** a wait hook wakes a joined Codex chat ([#1481](https://github.com/avivsinai/agent-message-queue/issues/1481)) ([70db15f](https://github.com/avivsinai/agent-message-queue/commit/70db15f023f58986c98ad2187d2f81ab56856d46))
* **coop:** join and leave bind a Codex thread ([#1480](https://github.com/avivsinai/agent-message-queue/issues/1480)) ([b581c85](https://github.com/avivsinai/agent-message-queue/commit/b581c852aac169427b80175ad1dbff96d757a28a))

## [0.142.2](https://github.com/avivsinai/agent-message-queue/compare/v0.142.1...v0.142.2) (2026-11-12)


### Bug Fixes

* **remote:** a submit refused for any reason never runs later ([#1477](https://github.com/avivsinai/agent-message-queue/issues/1477)) ([ca527ad](https://github.com/avivsinai/agent-message-queue/commit/ca527adb9e00957563dd868b77a1d4629d3276a5))

## [0.142.1](https://github.com/avivsinai/agent-message-queue/compare/v0.142.0...v0.142.1) (2026-11-12)


### Bug Fixes

* **coop:** join says when it took a handle from a session that does not run ([#1475](https://github.com/avivsinai/agent-message-queue/issues/1475)) ([3b42d5f](https://github.com/avivsinai/agent-message-queue/commit/3b42d5f05e6b8a103511977997da6ddf74c31ae2))

## [0.142.0](https://github.com/avivsinai/agent-message-queue/compare/v0.141.0...v0.142.0) (2026-11-12)


### Features

* **coop:** a desktop chat keeps its handle across /clear ([#1471](https://github.com/avivsinai/agent-message-queue/issues/1471)) ([0cdb037](https://github.com/avivsinai/agent-message-queue/commit/0cdb0372081917711af8112abc508acc00e36543))
* **coop:** join takes a default handle ([#1470](https://github.com/avivsinai/agent-message-queue/issues/1470)) ([eaa2f75](https://github.com/avivsinai/agent-message-queue/commit/eaa2f75064a79e82b31c6d440ffa116d38880c59))
* **who:** an agent whose wait hook runs is active ([#1472](https://github.com/avivsinai/agent-message-queue/issues/1472)) ([1048199](https://github.com/avivsinai/agent-message-queue/commit/1048199b666e487c10171216f42c4d736adacb68))


### Bug Fixes

* **coop:** a session with no handle is told a fix that works there ([#1469](https://github.com/avivsinai/agent-message-queue/issues/1469)) ([dfcdefb](https://github.com/avivsinai/agent-message-queue/commit/dfcdefb8d59529b9f69fe733af7e4c5276ddc812))


### Performance Improvements

* **coop:** the waiter reads each unread message once ([#1473](https://github.com/avivsinai/agent-message-queue/issues/1473)) ([51d67cd](https://github.com/avivsinai/agent-message-queue/commit/51d67cd4f1e43075f56d42c33c9712b81d3f429e))

## [0.141.0](https://github.com/avivsinai/agent-message-queue/compare/v0.140.1...v0.141.0) (2026-11-11)


### Features

* **coop:** a wait hook wakes a session that no wake rings ([#1465](https://github.com/avivsinai/agent-message-queue/issues/1465)) ([ad516df](https://github.com/avivsinai/agent-message-queue/commit/ad516df1e0d196c6251b13cbaffe1c5e692ef8ac))
* **coop:** join binds a Claude Code session to a handle ([#1464](https://github.com/avivsinai/agent-message-queue/issues/1464)) ([a24a09b](https://github.com/avivsinai/agent-message-queue/commit/a24a09bd227cefc868c4d60649fc7df653d5b354))

## [0.140.1](https://github.com/avivsinai/agent-message-queue/compare/v0.140.0...v0.140.1) (2026-11-11)


### Performance Improvements

* **remote:** an idle serve stops re-reading unchanged request records ([#1460](https://github.com/avivsinai/agent-message-queue/issues/1460)) ([f476eec](https://github.com/avivsinai/agent-message-queue/commit/f476eec5dd71049beb74e3ed7d1dfa383eb49d57))

## [0.140.0](https://github.com/avivsinai/agent-message-queue/compare/v0.139.0...v0.140.0) (2026-11-11)


### Bug Fixes

* **board:** Codex windows align to the reported reset; last audit items ([#1458](https://github.com/avivsinai/agent-message-queue/issues/1458)) ([a70ec1b](https://github.com/avivsinai/agent-message-queue/commit/a70ec1b59f2add5fb051bc4c5fe2eba8ea2b7922))
* **remote:** a stopped or unanswered Claude subagent's Buzz dialog closes ([#1456](https://github.com/avivsinai/agent-message-queue/issues/1456)) ([bc54d42](https://github.com/avivsinai/agent-message-queue/commit/bc54d42feac1401dab71315924bfa59a1753a0bf))

## [0.139.0](https://github.com/avivsinai/agent-message-queue/compare/v0.138.0...v0.139.0) (2026-11-10)


### ⚠ BREAKING CHANGES

* **launchapi:** remove the Inspect, Focus and Close API

### refactor

* **launchapi:** remove the Inspect, Focus and Close API ([fe726c1](https://github.com/avivsinai/agent-message-queue/commit/fe726c149522fffae4ea7933e05ba47ddc431a67))


### Features

* **pi:** the reference bridge applies an exact cancel (revision 5) ([#1439](https://github.com/avivsinai/agent-message-queue/issues/1439)) ([19766f4](https://github.com/avivsinai/agent-message-queue/commit/19766f4000fb0286146844d45f9c8a4b25243f30))
* **remote:** the owner can release a stuck uncertain Claude request ([#1452](https://github.com/avivsinai/agent-message-queue/issues/1452)) ([7ee2aaf](https://github.com/avivsinai/agent-message-queue/commit/7ee2aaf5b0faf749fd58e3222c3a607a1baf63a8))


### Bug Fixes

* **acp:** a steered command no longer blocks the reader; races closed ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **ci:** release-tag parses again, and CI checks workflow syntax ([#1453](https://github.com/avivsinai/agent-message-queue/issues/1453)) ([5b73090](https://github.com/avivsinai/agent-message-queue/commit/5b7309018541ed1496f9e55d7bf0d3490b9c52c1))
* **acp:** the machine agent never rewrites Claude settings ([#1446](https://github.com/avivsinai/agent-message-queue/issues/1446)) ([631cce1](https://github.com/avivsinai/agent-message-queue/commit/631cce13baba1f291dc17f3a7acabe4a41db3eda))
* **board:** a removed worktree or too many repos no longer hides work ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **board:** every thread, less re-reading, serves stay discoverable ([#1443](https://github.com/avivsinai/agent-message-queue/issues/1443)) ([fa5d448](https://github.com/avivsinai/agent-message-queue/commit/fa5d448f3353073711d71252c8f8580f9af20c1f))
* **bridge:** a crashed v3 transfer no longer blocks its peer ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **bridge:** crash-safe enqueue, one identifier grammar, no wake wait ([#1444](https://github.com/avivsinai/agent-message-queue/issues/1444)) ([f9207c4](https://github.com/avivsinai/agent-message-queue/commit/f9207c4a304199fe76842a12f4eeae7ea9ecd8be))
* **cli:** --strict applies to receipts and thread ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))
* **cleanup:** remaining safe audit items, cleanup, wake, trace, upgrade, launch ([#1449](https://github.com/avivsinai/agent-message-queue/issues/1449)) ([cd86612](https://github.com/avivsinai/agent-message-queue/commit/cd86612d030f131ba24150410f83e3dff6bfe4ec))
* **cli:** a prompt nobody answered is never taken as yes ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))
* **cli:** commands return the documented exit codes ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **cli:** doctor names a malformed .amqrc and reads the base config ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **cli:** list --session with an unknown session is refused ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))
* **dlq:** a missing id leaves no lock file; purge removes the lock ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))
* **doctor:** --fix-wake-locks reads the base config for a session ([d11f576](https://github.com/avivsinai/agent-message-queue/commit/d11f576348b83ac6275c3752a0c0fcc0c1964530))
* **fsq:** DLQ directories are durable before the source is removed ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **fsq:** mailbox repair flushes directories on Windows ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))
* **integration:** symphony init keeps other hook keys ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **keepalive:** bounded stream logs, stable roots, no app start ([#1442](https://github.com/avivsinai/agent-message-queue/issues/1442)) ([3548162](https://github.com/avivsinai/agent-message-queue/commit/3548162a53d377194013348b17da2fe3795e77ec))
* **launch:** a crashed tmux join recovers and keeps its kept seats ([fe726c1](https://github.com/avivsinai/agent-message-queue/commit/fe726c149522fffae4ea7933e05ba47ddc431a67))
* **launch:** any Cursor build that passes the probe starts fresh ([fe726c1](https://github.com/avivsinai/agent-message-queue/commit/fe726c149522fffae4ea7933e05ba47ddc431a67))
* **launch:** Apply keeps its result when the lease release fails ([fe726c1](https://github.com/avivsinai/agent-message-queue/commit/fe726c149522fffae4ea7933e05ba47ddc431a67))
* **launch:** on_live keep relaunches a closed bound session ([fe726c1](https://github.com/avivsinai/agent-message-queue/commit/fe726c149522fffae4ea7933e05ba47ddc431a67))
* **launch:** Reclaim survives a device renumbering ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **remote:** Claude dialogs close without guessing the call; cheaper admission ([#1450](https://github.com/avivsinai/agent-message-queue/issues/1450)) ([6f29cd2](https://github.com/avivsinai/agent-message-queue/commit/6f29cd2ffc0fc0bcbc54b8bed3d6590d6ced4ed9))
* **remote:** pi adapter keeps unfinished runs after a restart ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **remote:** refusals reach the caller and link state survives a crash ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **remote:** share --dry-run makes the same decisions as the real run ([#1448](https://github.com/avivsinai/agent-message-queue/issues/1448)) ([71ef0f4](https://github.com/avivsinai/agent-message-queue/commit/71ef0f47540969a96cde708b16b4900abf46decc))
* **remote:** up respawns a crashed serve, oversize replies, outbox prune ([#1445](https://github.com/avivsinai/agent-message-queue/issues/1445)) ([174f087](https://github.com/avivsinai/agent-message-queue/commit/174f08710987c2a06189a52dfe08acfaea7fad45))
* **route:** source ownership compares directory identity ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))
* **route:** the root walk stops before the home directory ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))
* **update:** a started update check lands before the command exits ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))
* **upgrade:** --all skips companions that are already current ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))


### Performance Improvements

* **acp:** the machine agent works on file changes, not every 2 s ([#1454](https://github.com/avivsinai/agent-message-queue/issues/1454)) ([01e9acb](https://github.com/avivsinai/agent-message-queue/commit/01e9acb8a013038da5a342a1c4a5efa2a202b0a4))
* **wake:** a failed command write frees its event key ([54a7dcc](https://github.com/avivsinai/agent-message-queue/commit/54a7dcc5786d6469026fa4eb11de48409d5c8ea8))
* **wake:** a failed interrupt-key injector runs once per cohort ([d11f576](https://github.com/avivsinai/agent-message-queue/commit/d11f576348b83ac6275c3752a0c0fcc0c1964530))
* **wake:** a stale dialog temp file no longer keeps the hook gate ([d11f576](https://github.com/avivsinai/agent-message-queue/commit/d11f576348b83ac6275c3752a0c0fcc0c1964530))
* **wake:** check schema 2 reports started_at and baseline_at ([d11f576](https://github.com/avivsinai/agent-message-queue/commit/d11f576348b83ac6275c3752a0c0fcc0c1964530))
* **wake:** commands on an existing wake create no mailbox ([d11f576](https://github.com/avivsinai/agent-message-queue/commit/d11f576348b83ac6275c3752a0c0fcc0c1964530))
* **wake:** repair accepts a dead wake whose pid was reused ([d11f576](https://github.com/avivsinai/agent-message-queue/commit/d11f576348b83ac6275c3752a0c0fcc0c1964530))
* **wake:** the notification journal keeps rotating when it is full ([7ee9c46](https://github.com/avivsinai/agent-message-queue/commit/7ee9c46f7dbc9db8aa19da45a66a3ec6863e7ebf))

## [0.138.0](https://github.com/avivsinai/agent-message-queue/compare/v0.137.9...v0.138.0) (2026-11-10)


### Features

* **pi:** a pi extension's own prompt can be answered from Buzz ([#1436](https://github.com/avivsinai/agent-message-queue/issues/1436)) ([92e507c](https://github.com/avivsinai/agent-message-queue/commit/92e507cf73fd923767839d50a2a7bbc5a5aa3d41))

## [0.137.9](https://github.com/avivsinai/agent-message-queue/compare/v0.137.8...v0.137.9) (2026-11-09)


### Bug Fixes

* **board:** the board's headline names only what needs the owner ([#1432](https://github.com/avivsinai/agent-message-queue/issues/1432)) ([1e67e8c](https://github.com/avivsinai/agent-message-queue/commit/1e67e8c8ffdb56e9ff87df90fd8ece6b05da84cb))
* **launch:** say when Codex's automatic reviewer keeps approvals off Buzz ([#1433](https://github.com/avivsinai/agent-message-queue/issues/1433)) ([ca56c48](https://github.com/avivsinai/agent-message-queue/commit/ca56c48a31a6f8dd7e0a82da1e54017120d93448))

## [0.137.8](https://github.com/avivsinai/agent-message-queue/compare/v0.137.7...v0.137.8) (2026-11-09)


### Bug Fixes

* **board:** showing the board refreshes a stale snapshot first ([#1430](https://github.com/avivsinai/agent-message-queue/issues/1430)) ([d29d65f](https://github.com/avivsinai/agent-message-queue/commit/d29d65ff3712cdcdbcf4cec1d5b711dda8f643cd))

## [0.137.7](https://github.com/avivsinai/agent-message-queue/compare/v0.137.6...v0.137.7) (2026-11-09)


### Bug Fixes

* **fsq:** saved AMQ state survives a reboot that renumbers the disk ([7cde5aa](https://github.com/avivsinai/agent-message-queue/commit/7cde5aa278b6056b48074f91227bb2a925931895))
* **launch:** launch trust is confirmed once more after this upgrade ([7cde5aa](https://github.com/avivsinai/agent-message-queue/commit/7cde5aa278b6056b48074f91227bb2a925931895))

## [0.137.6](https://github.com/avivsinai/agent-message-queue/compare/v0.137.5...v0.137.6) (2026-11-09)


### Features

* **launch:** a Codex daemon seat needs no Codex setting ([#1426](https://github.com/avivsinai/agent-message-queue/issues/1426)) ([9beb8e4](https://github.com/avivsinai/agent-message-queue/commit/9beb8e48628dde6af03887d5ee6cc6d1542e1812))

## [0.137.5](https://github.com/avivsinai/agent-message-queue/compare/v0.137.4...v0.137.5) (2026-11-09)


### Features

* **launch:** a daemon-bound Codex seat resumes on its daemon ([#1424](https://github.com/avivsinai/agent-message-queue/issues/1424)) ([be03016](https://github.com/avivsinai/agent-message-queue/commit/be0301673c943d3d14f82787f0fcf2c6e8e7a1a4))

## [0.137.4](https://github.com/avivsinai/agent-message-queue/compare/v0.137.3...v0.137.4) (2026-11-09)


### Features

* **remote:** a slash command typed in Buzz runs in the session ([#1418](https://github.com/avivsinai/agent-message-queue/issues/1418)) ([7a313ac](https://github.com/avivsinai/agent-message-queue/commit/7a313acb39670c6a28d576e2a0b8072fa0b0fd5d))

## [0.137.3](https://github.com/avivsinai/agent-message-queue/compare/v0.137.2...v0.137.3) (2026-11-09)


### Bug Fixes

* **remote:** a Buzz turn's answer shows once in its channel ([#1420](https://github.com/avivsinai/agent-message-queue/issues/1420)) ([c22ec87](https://github.com/avivsinai/agent-message-queue/commit/c22ec872373f6d30a406557cdd10e94d1b6e25df))

## [0.137.2](https://github.com/avivsinai/agent-message-queue/compare/v0.137.1...v0.137.2) (2026-11-09)


### Features

* **receipt:** trace and receipts show an owed receipt ([#1413](https://github.com/avivsinai/agent-message-queue/issues/1413)) ([c12a097](https://github.com/avivsinai/agent-message-queue/commit/c12a0972e0595cbed3fc7ac39a617b8140ba8c3d))
* **route:** route explain names its source; route peers shows reply-back ([#1414](https://github.com/avivsinai/agent-message-queue/issues/1414)) ([d932411](https://github.com/avivsinai/agent-message-queue/commit/d9324115f87bcb3a3ccadc7f09bc927f21f9314d))
* **trace:** trace and thread open follow a message across projects ([#1417](https://github.com/avivsinai/agent-message-queue/issues/1417)) ([f782b8a](https://github.com/avivsinai/agent-message-queue/commit/f782b8a980c7d98d45a665fdff1cdd507756148b))


### Bug Fixes

* **acp:** the in-doubt final-post line does not claim a crash ([#1416](https://github.com/avivsinai/agent-message-queue/issues/1416)) ([f2ae8ea](https://github.com/avivsinai/agent-message-queue/commit/f2ae8eab756a3c941b7d8bf10e1ea26269f7246c))
* **remote:** attach --self --native with no root uses the machine root ([#1415](https://github.com/avivsinai/agent-message-queue/issues/1415)) ([7535a1a](https://github.com/avivsinai/agent-message-queue/commit/7535a1a620381d7d9693b30dd90b11b3b42e43c6))

## [0.137.1](https://github.com/avivsinai/agent-message-queue/compare/v0.137.0...v0.137.1) (2026-11-08)


### Features

* **remote:** amq-remote statusline shows a session's Buzz link ([#1408](https://github.com/avivsinai/agent-message-queue/issues/1408)) ([8e44f85](https://github.com/avivsinai/agent-message-queue/commit/8e44f85a227a147990e92e46caf136dc17ba012b))


### Bug Fixes

* **acp:** owner decisions from Buzz act only on the verified event ([#1405](https://github.com/avivsinai/agent-message-queue/issues/1405)) ([fb9b74b](https://github.com/avivsinai/agent-message-queue/commit/fb9b74bc17444891de5d71b89a762c52ba637f9c))

## [0.137.0](https://github.com/avivsinai/agent-message-queue/compare/v0.136.0...v0.137.0) (2026-11-08)


### Features

* **acp:** Buzz mail carries the verified signed event ([#1393](https://github.com/avivsinai/agent-message-queue/issues/1393)) ([6d9223e](https://github.com/avivsinai/agent-message-queue/commit/6d9223e9a9200eb29eebd8f422c7c0c895178b55))
* **launch:** bind managed Codex seats to an existing daemon ([#1402](https://github.com/avivsinai/agent-message-queue/issues/1402)) ([e83cf13](https://github.com/avivsinai/agent-message-queue/commit/e83cf1320ab8195e1ca2fb6e6a13157db8c200b4))
* **launch:** preserve Codex settings on native resume ([#1406](https://github.com/avivsinai/agent-message-queue/issues/1406)) ([a39df93](https://github.com/avivsinai/agent-message-queue/commit/a39df93fdcb60f09994ecc817cd0f1b58157e2e2))


### Bug Fixes

* a failed Codex probe never ends a session; store prune and installed paths ([#1397](https://github.com/avivsinai/agent-message-queue/issues/1397)) ([8f9d824](https://github.com/avivsinai/agent-message-queue/commit/8f9d824ed328bd0c78f8745279e28ff047d6fa17))
* **acp:** an idle machine agent stops polling answered dialogs ([#1404](https://github.com/avivsinai/agent-message-queue/issues/1404)) ([f9a0b58](https://github.com/avivsinai/agent-message-queue/commit/f9a0b58c82ce6e6c4135d251afcee4df0c7f8b80))
* **board:** an idle refresh writes almost nothing ([#1395](https://github.com/avivsinai/agent-message-queue/issues/1395)) ([778ce30](https://github.com/avivsinai/agent-message-queue/commit/778ce303df41532bca92b6183a0673a5682426c5))
* **fsq:** durable new directories; no test seams in production ([#1396](https://github.com/avivsinai/agent-message-queue/issues/1396)) ([26fcf1f](https://github.com/avivsinai/agent-message-queue/commit/26fcf1f06fce0fc537d276df69d4c0f049c3be5d))
* **remote:** a Claude permission hook ends when its dialog is answered in the terminal ([#1400](https://github.com/avivsinai/agent-message-queue/issues/1400)) ([9015860](https://github.com/avivsinai/agent-message-queue/commit/901586090f70b972c115873f117a6c14a1eaaff0))

## [0.136.0](https://github.com/avivsinai/agent-message-queue/compare/v0.135.0...v0.136.0) (2026-11-08)


### Bug Fixes

* **acp:** Codex app-server sessions get a machine-agent channel ([#1387](https://github.com/avivsinai/agent-message-queue/issues/1387)) ([a3d7ea1](https://github.com/avivsinai/agent-message-queue/commit/a3d7ea1c951c334a5862f0d94363b6caef76f45f))
* **acp:** idle hosts stop paying for fsyncs and inbox listings ([#1385](https://github.com/avivsinai/agent-message-queue/issues/1385)) ([df42ee1](https://github.com/avivsinai/agent-message-queue/commit/df42ee1ab607c2f8919388d6bf1b73ec8a1b93b7))
* **wake:** long-running processes run from AMQ's own version store ([#1379](https://github.com/avivsinai/agent-message-queue/issues/1379)) ([57ded60](https://github.com/avivsinai/agent-message-queue/commit/57ded60b114e87bfb1850ef5ba1b116b769ea323))

## [0.135.0](https://github.com/avivsinai/agent-message-queue/compare/v0.134.0...v0.135.0) (2026-11-08)


### Bug Fixes

* **fsq:** state files refuse a symlinked directory below their root ([#1382](https://github.com/avivsinai/agent-message-queue/issues/1382)) ([b3a4656](https://github.com/avivsinai/agent-message-queue/commit/b3a4656e2a14db5f5806ca98d13d1bbc088f32ab))
* **state:** every AMQ state file refuses a symlinked directory ([#1383](https://github.com/avivsinai/agent-message-queue/issues/1383)) ([4fca827](https://github.com/avivsinai/agent-message-queue/commit/4fca827373dc66a4bdf04c61fe07b8caf7e05857))

## [0.134.0](https://github.com/avivsinai/agent-message-queue/compare/v0.133.0...v0.134.0) (2026-11-07)


### Bug Fixes

* **pi:** one owner per seat, and a request keeps its real result ([#1378](https://github.com/avivsinai/agent-message-queue/issues/1378)) ([3c8696c](https://github.com/avivsinai/agent-message-queue/commit/3c8696c8635da21daf19cf2c2a0b921c463a8b39))

## [0.133.0](https://github.com/avivsinai/agent-message-queue/compare/v0.132.0...v0.133.0) (2026-11-07)


### Features

* **remote:** a resumed Claude seat gets its Buzz channel back ([#1374](https://github.com/avivsinai/agent-message-queue/issues/1374)) ([e0dc4b7](https://github.com/avivsinai/agent-message-queue/commit/e0dc4b7c4d8cd701b9efab89f191c05064ea7f17))
* **remote:** a resumed session gets its Buzz channel back ([#1369](https://github.com/avivsinai/agent-message-queue/issues/1369)) ([db1df0e](https://github.com/avivsinai/agent-message-queue/commit/db1df0efb307001e52f9f5fd72040f89e5fb3725))


### Bug Fixes

* **receipt:** a failed drained receipt is written by the next drain ([#1376](https://github.com/avivsinai/agent-message-queue/issues/1376)) ([be456ae](https://github.com/avivsinai/agent-message-queue/commit/be456ae5c7138596dfc46f97163dd012e6843803))
* **remote:** a mailbox seat's channel is named by its handle ([#1371](https://github.com/avivsinai/agent-message-queue/issues/1371)) ([743252e](https://github.com/avivsinai/agent-message-queue/commit/743252e73a42ca629339864daa191673fe666639))
* **remote:** Claude hooks start nothing when no session is live ([#1367](https://github.com/avivsinai/agent-message-queue/issues/1367)) ([8e70a4d](https://github.com/avivsinai/agent-message-queue/commit/8e70a4db7fb25c5b1dd9535a2ff69968fc504066))
* **remote:** the request store recovers from faults and stale cancels ([#1375](https://github.com/avivsinai/agent-message-queue/issues/1375)) ([387d8a1](https://github.com/avivsinai/agent-message-queue/commit/387d8a15a9d516fcf50b47da93ae2b03cedf2372))
* **wake:** a dialog hold closes when its Claude process exits ([#1365](https://github.com/avivsinai/agent-message-queue/issues/1365)) ([1ad89c7](https://github.com/avivsinai/agent-message-queue/commit/1ad89c71f700949b6e721da3694d3b0c22d39d56))
* **wake:** an upgrade never silences an older running wake ([#1373](https://github.com/avivsinai/agent-message-queue/issues/1373)) ([2a6d739](https://github.com/avivsinai/agent-message-queue/commit/2a6d7394617993ce70f41cbf3a386fc8b99e60b8))

## [0.132.0](https://github.com/avivsinai/agent-message-queue/compare/v0.131.0...v0.132.0) (2026-11-07)


### Bug Fixes

* **board:** compaction crash safety and one rule for open requests ([35694c4](https://github.com/avivsinai/agent-message-queue/commit/35694c4f36a8ed75cc34f2b94af18622a3382582))
* **cleanup:** history cleanup keeps what open obligations still need ([35694c4](https://github.com/avivsinai/agent-message-queue/commit/35694c4f36a8ed75cc34f2b94af18622a3382582))
* **pi:** host outcomes follow the contract; Buzz images fetch safely ([#1361](https://github.com/avivsinai/agent-message-queue/issues/1361)) ([cb6a017](https://github.com/avivsinai/agent-message-queue/commit/cb6a0176c6675aabac7a3997e93d4f01f4f4871f))
* **remote:** a mirrored turn keeps its whole answer and its own work ([#1362](https://github.com/avivsinai/agent-message-queue/issues/1362)) ([3711fc2](https://github.com/avivsinai/agent-message-queue/commit/3711fc2d62d2af12275f95a7fc38fb5b05b961a3))
* **remote:** approvals wait until answered; doctor keeps owner choices ([#1359](https://github.com/avivsinai/agent-message-queue/issues/1359)) ([6a363c7](https://github.com/avivsinai/agent-message-queue/commit/6a363c72e4ce278e72c4788c1ada10021eb51696))
* **remote:** up.log lines are locked and timestamped; link log per cause ([35694c4](https://github.com/avivsinai/agent-message-queue/commit/35694c4f36a8ed75cc34f2b94af18622a3382582))
* **wake:** a held doorbell comes back after every Claude dialog closes ([#1358](https://github.com/avivsinai/agent-message-queue/issues/1358)) ([bc909c6](https://github.com/avivsinai/agent-message-queue/commit/bc909c6947c24d6f57dcdd82b391d84bb40759e4))

## [0.131.0](https://github.com/avivsinai/agent-message-queue/compare/v0.130.0...v0.131.0) (2026-11-06)


### Features

* **remote:** amq-remote hands out the pi bridge it was built with ([#1356](https://github.com/avivsinai/agent-message-queue/issues/1356)) ([8edd54a](https://github.com/avivsinai/agent-message-queue/commit/8edd54a942c5ecd9140a48438c7c93621ce0bd4d))

## [0.130.0](https://github.com/avivsinai/agent-message-queue/compare/v0.129.0...v0.130.0) (2026-11-06)


### Features

* **remote:** an image sent in Buzz reaches the agent as a local file ([#1354](https://github.com/avivsinai/agent-message-queue/issues/1354)) ([02ca3da](https://github.com/avivsinai/agent-message-queue/commit/02ca3daa0c80b4c2d826e01cd9f8c0fee0c3340f))

## [0.129.0](https://github.com/avivsinai/agent-message-queue/compare/v0.128.0...v0.129.0) (2026-11-06)


### Features

* **pi:** a host application embeds the AMQ pi bridge ([#1352](https://github.com/avivsinai/agent-message-queue/issues/1352)) ([56fbbb4](https://github.com/avivsinai/agent-message-queue/commit/56fbbb46d51aff39bffecdaecc2e28f55958f2d6))

## [0.128.0](https://github.com/avivsinai/agent-message-queue/compare/v0.127.3...v0.128.0) (2026-11-06)


### Features

* AMQ disk use stays bounded without manual cleanup ([#1350](https://github.com/avivsinai/agent-message-queue/issues/1350)) ([84c1d37](https://github.com/avivsinai/agent-message-queue/commit/84c1d37dcfe42c80f83d7355705b0f9637aac768))
* **remote:** amq-remote doctor checks every mode and settings file ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))
* **remote:** doctor --fix repairs setup; a lost approval hook returns ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))
* **remote:** show a Claude turn live in the session's Buzz channel ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))
* **remote:** show finished Codex turns in the session's Buzz channel ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))
* **remote:** show finished pi runs in the session's Buzz channel ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))
* **remote:** turn the session mirror on or off from the CLI and skill ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))


### Bug Fixes

* **remote:** a mirror post never mentions anyone ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))
* **remote:** name a doorbell turn "AMQ message", or "Buzz" ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))
* **remote:** never post turns from before the mirror saw a session ([88763f1](https://github.com/avivsinai/agent-message-queue/commit/88763f187f0daff794b8a20732e5153a207bbb89))
* **wake:** close each dialog hold only on its own proof ([#1349](https://github.com/avivsinai/agent-message-queue/issues/1349)) ([71a371b](https://github.com/avivsinai/agent-message-queue/commit/71a371bade8c537a9c55f184a03c98190354521f))
* **wake:** self-upgrade and agent restart work after brew deletes the old image ([#1348](https://github.com/avivsinai/agent-message-queue/issues/1348)) ([184efac](https://github.com/avivsinai/agent-message-queue/commit/184efacbcba8b61f13a959dc1c80c7a34ac1d3b4))

## [0.127.3](https://github.com/avivsinai/agent-message-queue/compare/v0.127.2...v0.127.3) (2026-11-06)


### Bug Fixes

* **wake:** restore the dialog hold that never types into an open dialog ([0527d6b](https://github.com/avivsinai/agent-message-queue/commit/0527d6be0967a074d303000d5a0d8373454646ae))

## [0.127.2](https://github.com/avivsinai/agent-message-queue/compare/v0.127.1...v0.127.2) (2026-11-05)


### Bug Fixes

* **wake:** a doorbell no longer waits for a whole long turn ([#1343](https://github.com/avivsinai/agent-message-queue/issues/1343)) ([af2932d](https://github.com/avivsinai/agent-message-queue/commit/af2932decdb3e755bbb7bca0929bd0f8fa2f474a))

## [0.127.1](https://github.com/avivsinai/agent-message-queue/compare/v0.127.0...v0.127.1) (2026-11-05)


### Features

* **remote:** turn the session mirror on or off from the CLI and skill ([#1340](https://github.com/avivsinai/agent-message-queue/issues/1340)) ([6e8c956](https://github.com/avivsinai/agent-message-queue/commit/6e8c956649c097528f543f9879f43b07c5110764))

## [0.127.0](https://github.com/avivsinai/agent-message-queue/compare/v0.126.1...v0.127.0) (2026-11-05)


### Features

* **remote:** show each finished Claude turn in the session's Buzz channel ([#1338](https://github.com/avivsinai/agent-message-queue/issues/1338)) ([d2f334d](https://github.com/avivsinai/agent-message-queue/commit/d2f334d5a11ffe2c7e7f2f8ad9ab02b1abc4e1f7))

## [0.126.1](https://github.com/avivsinai/agent-message-queue/compare/v0.126.0...v0.126.1) (2026-11-03)


### Bug Fixes

* **remote:** show every dialog in the session's own Buzz channel ([#1335](https://github.com/avivsinai/agent-message-queue/issues/1335)) ([74fc1ea](https://github.com/avivsinai/agent-message-queue/commit/74fc1eafbcce2beeb2305a003314b70b1e4ad97b))

## [0.126.0](https://github.com/avivsinai/agent-message-queue/compare/v0.125.0...v0.126.0) (2026-11-03)


### Features

* **remote:** answer any harness approval dialog from Buzz ([798fb1a](https://github.com/avivsinai/agent-message-queue/commit/798fb1a5ed645bd6c713e6e84065fb943b5c4ab0))


### Bug Fixes

* **acp:** show status replies and post late answers in Buzz ([798fb1a](https://github.com/avivsinai/agent-message-queue/commit/798fb1a5ed645bd6c713e6e84065fb943b5c4ab0))

## [0.125.0](https://github.com/avivsinai/agent-message-queue/compare/v0.124.2...v0.125.0) (2026-11-02)


### Features

* **board:** one sentence per record, the Signal page, and true token totals ([#1331](https://github.com/avivsinai/agent-message-queue/issues/1331)) ([96dc2f9](https://github.com/avivsinai/agent-message-queue/commit/96dc2f960e60dce54f38d33bb062015f193fe9ab))

## [0.124.2](https://github.com/avivsinai/agent-message-queue/compare/v0.124.1...v0.124.2) (2026-11-02)


### Bug Fixes

* **board:** coverage notes name real gaps only ([#1329](https://github.com/avivsinai/agent-message-queue/issues/1329)) ([cdd2fdd](https://github.com/avivsinai/agent-message-queue/commit/cdd2fdd87213b4b0a91f1bee8f144dabb3d8b64d))

## [0.124.1](https://github.com/avivsinai/agent-message-queue/compare/v0.124.0...v0.124.1) (2026-11-02)


### Features

* **board:** show an open bead's description and notes in its details ([#1327](https://github.com/avivsinai/agent-message-queue/issues/1327)) ([dc5d1c8](https://github.com/avivsinai/agent-message-queue/commit/dc5d1c897e3c357f01642163999d32ca450adbf3))

## [0.124.0](https://github.com/avivsinai/agent-message-queue/compare/v0.123.0...v0.124.0) (2026-11-02)


### Features

* **board:** requests view built from message facts, with on-demand labels ([#1325](https://github.com/avivsinai/agent-message-queue/issues/1325)) ([0f95b86](https://github.com/avivsinai/agent-message-queue/commit/0f95b863bbb95cb062295194994f42d412682e41))


### Bug Fixes

* **cli:** a reply to a todo is a status; a decision alone closes nothing ([#1324](https://github.com/avivsinai/agent-message-queue/issues/1324)) ([6093a5b](https://github.com/avivsinai/agent-message-queue/commit/6093a5b671a6bde750c85a730b42ea6f5ef9cb63))

## [0.123.0](https://github.com/avivsinai/agent-message-queue/compare/v0.122.0...v0.123.0) (2026-11-01)


### Features

* **board:** Floor view, one station per agent seat with its state ([#1322](https://github.com/avivsinai/agent-message-queue/issues/1322)) ([835dd6d](https://github.com/avivsinai/agent-message-queue/commit/835dd6dbfa2cff7581e0dcb6e79048a36c47da88))

## [0.122.0](https://github.com/avivsinai/agent-message-queue/compare/v0.121.0...v0.122.0) (2026-11-01)


### Features

* **board:** Flow view, one kanban of all work by stage, with shipped PRs ([#1320](https://github.com/avivsinai/agent-message-queue/issues/1320)) ([34556fe](https://github.com/avivsinai/agent-message-queue/commit/34556fe69c5d6f3f850e6ec61f83bd47278ad790))

## [0.121.0](https://github.com/avivsinai/agent-message-queue/compare/v0.120.2...v0.121.0) (2026-11-01)


### Features

* **remote:** deliver every request to a mailbox target instead of refusing busy ([#1316](https://github.com/avivsinai/agent-message-queue/issues/1316)) ([6119085](https://github.com/avivsinai/agent-message-queue/commit/6119085879c256eaeb58705530feb84867e70898))

## [0.120.2](https://github.com/avivsinai/agent-message-queue/compare/v0.120.1...v0.120.2) (2026-11-01)


### Bug Fixes

* **build:** pin gofmt and lint to the go line when go.mod has no toolchain line ([#1315](https://github.com/avivsinai/agent-message-queue/issues/1315)) ([0165f8a](https://github.com/avivsinai/agent-message-queue/commit/0165f8afd0b47aee4de6c2f0dc4830bc7f4e33a9))
* **wake:** exit when the wake directory's volume is revoked instead of staying deaf ([#1317](https://github.com/avivsinai/agent-message-queue/issues/1317)) ([cf90e6d](https://github.com/avivsinai/agent-message-queue/commit/cf90e6d5ce67cf6846eb65af304819ebb8d0e445))

## [0.120.1](https://github.com/avivsinai/agent-message-queue/compare/v0.120.0...v0.120.1) (2026-10-31)


### Bug Fixes

* **doctor:** report unresponsive notification loops ([#1313](https://github.com/avivsinai/agent-message-queue/issues/1313)) ([1c26c7c](https://github.com/avivsinai/agent-message-queue/commit/1c26c7c8a1a9eeda1431b39ea6e504b728b3ee27))


### Dependencies

* bump github.com/btcsuite/btcd/btcec/v2 from 2.5.0 to 2.5.1 ([#1307](https://github.com/avivsinai/agent-message-queue/issues/1307)) ([38facdf](https://github.com/avivsinai/agent-message-queue/commit/38facdf735be2ebadaeb24fa27922e5164413e35))

## [0.120.0](https://github.com/avivsinai/agent-message-queue/compare/v0.119.3...v0.120.0) (2026-10-30)


### Features

* **board:** link an ask to the task it names by exact id ([#1310](https://github.com/avivsinai/agent-message-queue/issues/1310)) ([c5c0a7a](https://github.com/avivsinai/agent-message-queue/commit/c5c0a7a13245dac370f7e88856b486551aaa3441))

## [0.119.3](https://github.com/avivsinai/agent-message-queue/compare/v0.119.2...v0.119.3) (2026-10-30)


### Bug Fixes

* **remote:** support a Claude session with a custom CLAUDE_CONFIG_DIR ([#1308](https://github.com/avivsinai/agent-message-queue/issues/1308)) ([73ee206](https://github.com/avivsinai/agent-message-queue/commit/73ee206a010380f5b42a6b6de1a0a19aa4b37e11))

## [0.119.2](https://github.com/avivsinai/agent-message-queue/compare/v0.119.1...v0.119.2) (2026-10-29)


### Bug Fixes

* **remote:** say Disconnected on detach and hide a gone helper ([#1305](https://github.com/avivsinai/agent-message-queue/issues/1305)) ([638b12e](https://github.com/avivsinai/agent-message-queue/commit/638b12e457dfe32f18c24a3005daa1f3589da823))

## [0.119.1](https://github.com/avivsinai/agent-message-queue/compare/v0.119.0...v0.119.1) (2026-10-29)


### Bug Fixes

* **hooks:** follow CLAUDE_CONFIG_DIR, CODEX_HOME and disableAllHooks ([#1302](https://github.com/avivsinai/agent-message-queue/issues/1302)) ([1d681ba](https://github.com/avivsinai/agent-message-queue/commit/1d681ba3d429815abb8704a423383a11a72a4691))

## [0.119.0](https://github.com/avivsinai/agent-message-queue/compare/v0.118.0...v0.119.0) (2026-10-29)


### Features

* **wake:** ring a plain doorbell unless dialog hooks are installed ([#1300](https://github.com/avivsinai/agent-message-queue/issues/1300)) ([6f677e5](https://github.com/avivsinai/agent-message-queue/commit/6f677e58ff56e0f634e62c0cc22acdae42d0d752))

## [0.118.0](https://github.com/avivsinai/agent-message-queue/compare/v0.117.1...v0.118.0) (2026-10-29)


### Features

* **board:** show the asks that name a task and keep views small ([#1298](https://github.com/avivsinai/agent-message-queue/issues/1298)) ([8b1be15](https://github.com/avivsinai/agent-message-queue/commit/8b1be15595a58d8c52ba4cff838f00197e15f756))

## [0.117.1](https://github.com/avivsinai/agent-message-queue/compare/v0.117.0...v0.117.1) (2026-10-29)


### Bug Fixes

* **board:** do not report an empty Claude task list as a gap ([#1296](https://github.com/avivsinai/agent-message-queue/issues/1296)) ([4d63059](https://github.com/avivsinai/agent-message-queue/commit/4d63059e5dd629b32117d6e91a1065110095b481))

## [0.117.0](https://github.com/avivsinai/agent-message-queue/compare/v0.116.4...v0.117.0) (2026-10-29)


### Features

* **remote:** give other harnesses' sessions a Buzz channel ([#1293](https://github.com/avivsinai/agent-message-queue/issues/1293)) ([7233261](https://github.com/avivsinai/agent-message-queue/commit/72332616226fa9c16c105025ac44cfb9893e45fa))

## [0.116.4](https://github.com/avivsinai/agent-message-queue/compare/v0.116.3...v0.116.4) (2026-10-29)


### Bug Fixes

* **board:** read harness data on any harness version ([#1290](https://github.com/avivsinai/agent-message-queue/issues/1290)) ([e3a27fd](https://github.com/avivsinai/agent-message-queue/commit/e3a27fd1a47c5b9640231e26af3bda559f5354e8))
* **remote:** take a Claude turn's final text from the Stop hook ([#1289](https://github.com/avivsinai/agent-message-queue/issues/1289)) ([bce4978](https://github.com/avivsinai/agent-message-queue/commit/bce497871dfc208b4e7e7704e06260a68de40059))

## [0.116.3](https://github.com/avivsinai/agent-message-queue/compare/v0.116.2...v0.116.3) (2026-10-29)


### Bug Fixes

* **acp:** offer the Desktop check mark when the call binds late ([#1286](https://github.com/avivsinai/agent-message-queue/issues/1286)) ([d3ee78a](https://github.com/avivsinai/agent-message-queue/commit/d3ee78a047d704aac7e7044260e86c2e79be8eef))

## [0.116.2](https://github.com/avivsinai/agent-message-queue/compare/v0.116.1...v0.116.2) (2026-10-28)


### Bug Fixes

* **remote:** allow a Desktop ✅ after the agent's earlier reaction cleanup ([#1284](https://github.com/avivsinai/agent-message-queue/issues/1284)) ([838f582](https://github.com/avivsinai/agent-message-queue/commit/838f58230798dbc1b8b96833b6b233dae9372b86))

## [0.116.1](https://github.com/avivsinai/agent-message-queue/compare/v0.116.0...v0.116.1) (2026-10-28)


### Bug Fixes

* **ci:** synchronize remote approval fixtures ([#1281](https://github.com/avivsinai/agent-message-queue/issues/1281)) ([0b36d4a](https://github.com/avivsinai/agent-message-queue/commit/0b36d4ac91c124fe029b32da7b909121fcddda99))
* **remote:** prove Codex TUI mailbox session liveness ([#1282](https://github.com/avivsinai/agent-message-queue/issues/1282)) ([26a7bf5](https://github.com/avivsinai/agent-message-queue/commit/26a7bf5cc590498d5aa8d54115f02fa7603559d7))

## [0.116.0](https://github.com/avivsinai/agent-message-queue/compare/v0.115.3...v0.116.0) (2026-10-27)


### Features

* **remote:** one Buzz agent per machine with a private channel per session ([#1279](https://github.com/avivsinai/agent-message-queue/issues/1279)) ([dc16d9c](https://github.com/avivsinai/agent-message-queue/commit/dc16d9c903f3d424f5a58682ff554150d9111829))

## [0.115.3](https://github.com/avivsinai/agent-message-queue/compare/v0.115.2...v0.115.3) (2026-10-27)


### Bug Fixes

* **board:** retain referenced tasks in model candidates ([#1277](https://github.com/avivsinai/agent-message-queue/issues/1277)) ([373d691](https://github.com/avivsinai/agent-message-queue/commit/373d6917f0a8bad951bcb8e89a33d29dee91fb41))

## [0.115.2](https://github.com/avivsinai/agent-message-queue/compare/v0.115.1...v0.115.2) (2026-10-27)


### Bug Fixes

* **bridge:** send Bearer ring key for grokbot ([#1275](https://github.com/avivsinai/agent-message-queue/issues/1275)) ([7f4ea33](https://github.com/avivsinai/agent-message-queue/commit/7f4ea3343040aa7c337dd4589e6a6b369356e0db))

## [0.115.1](https://github.com/avivsinai/agent-message-queue/compare/v0.115.0...v0.115.1) (2026-10-27)


### Bug Fixes

* **board:** keep unassigned blocked work out of owner questions ([#1273](https://github.com/avivsinai/agent-message-queue/issues/1273)) ([2d4f865](https://github.com/avivsinai/agent-message-queue/commit/2d4f865e126c5ae5991b09e58cc07d9446369fdd))

## [0.115.0](https://github.com/avivsinai/agent-message-queue/compare/v0.114.2...v0.115.0) (2026-10-27)


### Features

* **wake:** queue Claude doorbells through its native inbox ([#1270](https://github.com/avivsinai/agent-message-queue/issues/1270)) ([0f5086c](https://github.com/avivsinai/agent-message-queue/commit/0f5086ca80837abdb9964f6127589fd5604486df))


### Bug Fixes

* **board:** read Claude 2.1.311 filesystem tasks ([#1271](https://github.com/avivsinai/agent-message-queue/issues/1271)) ([00b1d46](https://github.com/avivsinai/agent-message-queue/commit/00b1d46de655ee206d29586aff78f11eac5a5d50))

## [0.114.2](https://github.com/avivsinai/agent-message-queue/compare/v0.114.1...v0.114.2) (2026-10-27)


### Bug Fixes

* **swarm:** read native Claude team member identities ([#1268](https://github.com/avivsinai/agent-message-queue/issues/1268)) ([f9ca764](https://github.com/avivsinai/agent-message-queue/commit/f9ca764d60b32794cd77f799a13f81b5685efb14))

## [0.114.1](https://github.com/avivsinai/agent-message-queue/compare/v0.114.0...v0.114.1) (2026-10-27)


### Bug Fixes

* **board:** keep native pane small and task counts accurate ([#1266](https://github.com/avivsinai/agent-message-queue/issues/1266)) ([6e677d6](https://github.com/avivsinai/agent-message-queue/commit/6e677d64c2b84819548c4e2fdd25056fb1972621))

## [0.114.0](https://github.com/avivsinai/agent-message-queue/compare/v0.113.6...v0.114.0) (2026-10-27)


### Features

* **board:** reconcile tasks and show the next useful action ([#1264](https://github.com/avivsinai/agent-message-queue/issues/1264)) ([564c3e3](https://github.com/avivsinai/agent-message-queue/commit/564c3e35d2ec62b2f1840f6aab60947d99deeca7))


### Bug Fixes

* **remote:** report stopped login services accurately ([#1263](https://github.com/avivsinai/agent-message-queue/issues/1263)) ([782d265](https://github.com/avivsinai/agent-message-queue/commit/782d265020b55a2c999115d182f2146d93aa7011))

## [0.113.6](https://github.com/avivsinai/agent-message-queue/compare/v0.113.5...v0.113.6) (2026-10-26)


### Bug Fixes

* **coop:** preserve relay job control ([#1261](https://github.com/avivsinai/agent-message-queue/issues/1261)) ([926227a](https://github.com/avivsinai/agent-message-queue/commit/926227abbee029a27348ade4e9e125ecee1b6b35))

## [0.113.5](https://github.com/avivsinai/agent-message-queue/compare/v0.113.4...v0.113.5) (2026-10-26)


### Bug Fixes

* **wake:** verify notification loop health before reporting valid ([#1258](https://github.com/avivsinai/agent-message-queue/issues/1258)) ([475681d](https://github.com/avivsinai/agent-message-queue/commit/475681d237c38ea4194992e6ddb31fb6b4f74200))

## [0.113.4](https://github.com/avivsinai/agent-message-queue/compare/v0.113.3...v0.113.4) (2026-10-26)


### Features

* **remote:** carry the Buzz event id through the pi bridge ([#1254](https://github.com/avivsinai/agent-message-queue/issues/1254)) ([c15e866](https://github.com/avivsinai/agent-message-queue/commit/c15e86612b24d56d0f3640c29946766a6e0dc48b))
* **wake:** write darwin restart stages under ~/.amq/state ([#1255](https://github.com/avivsinai/agent-message-queue/issues/1255)) ([d51720b](https://github.com/avivsinai/agent-message-queue/commit/d51720b5741c3f9342b3a5a40ecba89f9c540503))


### Bug Fixes

* **usage:** keep plan limits fresh and recover collection ([#1253](https://github.com/avivsinai/agent-message-queue/issues/1253)) ([0738093](https://github.com/avivsinai/agent-message-queue/commit/0738093000f333619e52fef129d43c49bdfe07b9))
* **wake:** hold dialogs safely and bind startup release to its launch ([#1256](https://github.com/avivsinai/agent-message-queue/issues/1256)) ([c10d97c](https://github.com/avivsinai/agent-message-queue/commit/c10d97c43b6b73f794e5487d9e44f3ad548093ab))

## [0.113.3](https://github.com/avivsinai/agent-message-queue/compare/v0.113.2...v0.113.3) (2026-10-26)


### Bug Fixes

* **board:** close the panel with a second board command ([#1249](https://github.com/avivsinai/agent-message-queue/issues/1249)) ([a25d802](https://github.com/avivsinai/agent-message-queue/commit/a25d802658bebfad7d9be913785632fe34095076))
* **remote:** preserve busy cancellation and bind startup checks ([#1250](https://github.com/avivsinai/agent-message-queue/issues/1250)) ([4d2c37f](https://github.com/avivsinai/agent-message-queue/commit/4d2c37f2562046d62c91e04b36b074e714acccf9))
* **wake:** keep terminal notices out of harness composers ([#1251](https://github.com/avivsinai/agent-message-queue/issues/1251)) ([8d561e9](https://github.com/avivsinai/agent-message-queue/commit/8d561e9c62a2ab76ea61a0e4124881899d8f1f40))

## [0.113.2](https://github.com/avivsinai/agent-message-queue/compare/v0.113.1...v0.113.2) (2026-10-26)


### Bug Fixes

* **coop:** ring Codex seats at once unless a startup screen can show ([#1246](https://github.com/avivsinai/agent-message-queue/issues/1246)) ([676c44c](https://github.com/avivsinai/agent-message-queue/commit/676c44c42458e211dc1495aa501b30d875f78719))
* **wake:** show a notice at once when a dialog holds the doorbell ([#1247](https://github.com/avivsinai/agent-message-queue/issues/1247)) ([849d3d8](https://github.com/avivsinai/agent-message-queue/commit/849d3d8c4fae68ab6780e776a0486d38df604f1e))

## [0.113.1](https://github.com/avivsinai/agent-message-queue/compare/v0.113.0...v0.113.1) (2026-10-25)


### Bug Fixes

* **coop:** detect signed-in Codex daemon seats ([1c0cfca](https://github.com/avivsinai/agent-message-queue/commit/1c0cfca7e2116c362d10adb25bd1c039d9445a17))
* **coop:** require terminals before Codex startup ([#1243](https://github.com/avivsinai/agent-message-queue/issues/1243)) ([41119a1](https://github.com/avivsinai/agent-message-queue/commit/41119a100b2c36e2c7e20ad08414b3053140dfb0))
* **usage:** read symlinked homes and keep holds per home ([#1245](https://github.com/avivsinai/agent-message-queue/issues/1245)) ([df7f85b](https://github.com/avivsinai/agent-message-queue/commit/df7f85bf94d6ce67a0521921204bddbcd312d003))

## [0.113.0](https://github.com/avivsinai/agent-message-queue/compare/v0.112.0...v0.113.0) (2026-10-25)


### Features

* **board:** show Codex plan limits from app-server ([#1235](https://github.com/avivsinai/agent-message-queue/issues/1235)) ([7142efb](https://github.com/avivsinai/agent-message-queue/commit/7142efb8d1a7c3857f2e3d55774e882e5d3b0c68))


### Bug Fixes

* **board:** bound one-shot GitHub refreshes ([#1239](https://github.com/avivsinai/agent-message-queue/issues/1239)) ([de3c9e7](https://github.com/avivsinai/agent-message-queue/commit/de3c9e72fd557d3ba0dc80542eed7d63355f89f4))
* **coop:** warn when PATH hides a newer harness ([#1237](https://github.com/avivsinai/agent-message-queue/issues/1237)) ([200c696](https://github.com/avivsinai/agent-message-queue/commit/200c696ece366fdce1a1bf56e89fc34e505d87b6))
* **wake:** answer Cursor hooks with a neutral JSON object ([#1240](https://github.com/avivsinai/agent-message-queue/issues/1240)) ([e2c7320](https://github.com/avivsinai/agent-message-queue/commit/e2c7320aa3c184bcdd6cfd9a2c56d90d6f0409d3))
* **wake:** submit the Cursor doorbell after its paste settles ([#1236](https://github.com/avivsinai/agent-message-queue/issues/1236)) ([c1aab50](https://github.com/avivsinai/agent-message-queue/commit/c1aab508871285766fc9383d8b2984ca69fca789))

## [0.112.0](https://github.com/avivsinai/agent-message-queue/compare/v0.111.0...v0.112.0) (2026-10-25)


### Features

* **wake:** hold the doorbell while Cursor shows an approval prompt ([#1233](https://github.com/avivsinai/agent-message-queue/issues/1233)) ([cf991bd](https://github.com/avivsinai/agent-message-queue/commit/cf991bd3c1dc49d8c9d09a598385f572c8e8219c))


### Bug Fixes

* **board:** separate recent activity from live seats ([#1231](https://github.com/avivsinai/agent-message-queue/issues/1231)) ([e8ae799](https://github.com/avivsinai/agent-message-queue/commit/e8ae799834fbe37102d941177f196990d2ca23fb))
* **coop:** hold the doorbell through every Codex startup prompt ([#1232](https://github.com/avivsinai/agent-message-queue/issues/1232)) ([2855817](https://github.com/avivsinai/agent-message-queue/commit/2855817adc3014dd15caf243dbb6d4522c570630))
* **doctor:** show multiple Codex executables on PATH ([#1229](https://github.com/avivsinai/agent-message-queue/issues/1229)) ([72c37b3](https://github.com/avivsinai/agent-message-queue/commit/72c37b3e59745b93b1a32db988694822f7649a61))
* **remote:** register mailbox carriers for strict replies ([#1230](https://github.com/avivsinai/agent-message-queue/issues/1230)) ([1325454](https://github.com/avivsinai/agent-message-queue/commit/1325454cf8c4455ae5ff6ae126ac5e60eb2482ee))

## [0.111.0](https://github.com/avivsinai/agent-message-queue/compare/v0.110.0...v0.111.0) (2026-10-25)


### Features

* **remote:** deliver strict-share requests to AMQ mailboxes ([#1226](https://github.com/avivsinai/agent-message-queue/issues/1226)) ([2a779fe](https://github.com/avivsinai/agent-message-queue/commit/2a779fe2820eca674c174613dc0185671cdf9d4f))


### Bug Fixes

* **board:** count usage records once and say windows only when observed ([#1227](https://github.com/avivsinai/agent-message-queue/issues/1227)) ([1cd5c0d](https://github.com/avivsinai/agent-message-queue/commit/1cd5c0d25a620847e6a889da9095eb257ac0d8bf))

## [0.110.0](https://github.com/avivsinai/agent-message-queue/compare/v0.109.0...v0.110.0) (2026-10-25)


### Features

* **launch:** admit Codex workspace-write sandbox pins as provider arguments ([#1221](https://github.com/avivsinai/agent-message-queue/issues/1221)) ([b7e1058](https://github.com/avivsinai/agent-message-queue/commit/b7e1058d3ee2d126cc76b4c80b51695f9d62f3dd))
* **release:** create release PRs and tags with the release App ([#1224](https://github.com/avivsinai/agent-message-queue/issues/1224)) ([e5fb6b9](https://github.com/avivsinai/agent-message-queue/commit/e5fb6b9a05aa99a6b7976b3d107706148389c346))


### Bug Fixes

* **board:** page cells fit their longest value; document the live acceptance path ([#1222](https://github.com/avivsinai/agent-message-queue/issues/1222)) ([f5becb8](https://github.com/avivsinai/agent-message-queue/commit/f5becb8077d2f46eb5e19231fc3b296983a66e8c))
* **release:** request only the installed App permissions ([#1225](https://github.com/avivsinai/agent-message-queue/issues/1225)) ([79434c2](https://github.com/avivsinai/agent-message-queue/commit/79434c2b9487ee75c94c3fe41ad886b323272971))

## [0.109.0](https://github.com/avivsinai/agent-message-queue/compare/v0.108.0...v0.109.0) (2026-10-25)


### Features

* **board:** /board panel for Claude Code as an opt-in plugin ([#1216](https://github.com/avivsinai/agent-message-queue/issues/1216)) ([d8f37f4](https://github.com/avivsinai/agent-message-queue/commit/d8f37f4fcdfd2b0d5cb3afc38a48835a0fe5d46d))
* **board:** amq-board serve local live view ([#1215](https://github.com/avivsinai/agent-message-queue/issues/1215)) ([fd8e514](https://github.com/avivsinai/agent-message-queue/commit/fd8e514319a7ec9dcbdf6ba5f8563ca2b5bcb541))
* **board:** static page for amq-board ([#1209](https://github.com/avivsinai/agent-message-queue/issues/1209)) ([34f6f79](https://github.com/avivsinai/agent-message-queue/commit/34f6f79da153e2d4201e3d7685402aae80c7e712))


### Bug Fixes

* **board:** an open PR you authored waits on its reviewers, not on you ([#1218](https://github.com/avivsinai/agent-message-queue/issues/1218)) ([94cc0c9](https://github.com/avivsinai/agent-message-queue/commit/94cc0c92836142d7dbf88aa410ee5a728ddf1e9b))
* **board:** one uncountable mailbox is a note, not a degraded AMQ source ([#1217](https://github.com/avivsinai/agent-message-queue/issues/1217)) ([e5cbbcb](https://github.com/avivsinai/agent-message-queue/commit/e5cbbcb9a6255c1fc58fedf9934e9905978e56a2))
* **board:** read recent usage first so listing cannot starve the budget ([#1219](https://github.com/avivsinai/agent-message-queue/issues/1219)) ([1a05251](https://github.com/avivsinai/agent-message-queue/commit/1a0525119dffe66db201a1fe951107e0824cbbc9))
* **init:** create an explicit relative --root in the current directory ([#1213](https://github.com/avivsinai/agent-message-queue/issues/1213)) ([f02ccd6](https://github.com/avivsinai/agent-message-queue/commit/f02ccd6dbaed516b336c04c84773ea1612fd7df1))
* **owner-sign:** forbid core dumps before reading the owner key ([#1220](https://github.com/avivsinai/agent-message-queue/issues/1220)) ([b343868](https://github.com/avivsinai/agent-message-queue/commit/b343868f7f7dde2c93f76f1ab346a85eea742778))

## [0.108.0](https://github.com/avivsinai/agent-message-queue/compare/v0.107.0...v0.108.0) (2026-10-25)


### Features

* **board:** fleet board core with AMQ and beads sources ([#1172](https://github.com/avivsinai/agent-message-queue/issues/1172)) ([fdd2579](https://github.com/avivsinai/agent-message-queue/commit/fdd25792b13af93aed663b740edd7160be0ad9fd))
* **board:** GitHub source, board config, and external providers ([#1200](https://github.com/avivsinai/agent-message-queue/issues/1200)) ([e37f1be](https://github.com/avivsinai/agent-message-queue/commit/e37f1be4ed7e6cb079b1e62c36563bf9ccec6214))
* **board:** show Claude permission waits on their agents ([#1207](https://github.com/avivsinai/agent-message-queue/issues/1207)) ([8ec4dcf](https://github.com/avivsinai/agent-message-queue/commit/8ec4dcf6cf13bdacee999e42d56c074fa520ffca))
* **board:** show Codex goals for the current project ([#1202](https://github.com/avivsinai/agent-message-queue/issues/1202)) ([2defc0d](https://github.com/avivsinai/agent-message-queue/commit/2defc0dcc27aa073a644c84853f1ab346d446bfe))
* **board:** show usage per worker and limits per account ([#1203](https://github.com/avivsinai/agent-message-queue/issues/1203)) ([80d1841](https://github.com/avivsinai/agent-message-queue/commit/80d18411082b0ca348b4c543d932336e49a909b5))
* **cli:** classify agent registration from rosters and identity records ([#1195](https://github.com/avivsinai/agent-message-queue/issues/1195)) ([c3ca5db](https://github.com/avivsinai/agent-message-queue/commit/c3ca5db0c3edf6e3679a8de11c7fad47761f2422))
* **cli:** list open review requests, questions and todos per thread ([#1166](https://github.com/avivsinai/agent-message-queue/issues/1166)) ([fb36ddb](https://github.com/avivsinai/agent-message-queue/commit/fb36ddb23f1c71b0779115e1dbd46e917bed0064))
* **cli:** record and list which harness session belongs to each agent ([#1192](https://github.com/avivsinai/agent-message-queue/issues/1192)) ([1bbdac3](https://github.com/avivsinai/agent-message-queue/commit/1bbdac3108e453e6cba580ff651491124fc8a92d))
* **cli:** show every agent with its registration in who, presence and doctor ([#1196](https://github.com/avivsinai/agent-message-queue/issues/1196)) ([70410ed](https://github.com/avivsinai/agent-message-queue/commit/70410ed5b2b0d1a38b3878266b61ac55f55aa909))
* **coop:** one harness table, and generic wake behavior for unknown programs ([#1197](https://github.com/avivsinai/agent-message-queue/issues/1197)) ([59d17dc](https://github.com/avivsinai/agent-message-queue/commit/59d17dc210e72eaa55b63aec667b27e5d157bf9e))
* **coop:** record which harness runs under a handle ([#1201](https://github.com/avivsinai/agent-message-queue/issues/1201)) ([fed4fc9](https://github.com/avivsinai/agent-message-queue/commit/fed4fc96f38973e96224ba40174c69c4dfb8d39d))
* **launchapi:** let an embedder name the AMQ executable for managed panes ([#1186](https://github.com/avivsinai/agent-message-queue/issues/1186)) ([aaec267](https://github.com/avivsinai/agent-message-queue/commit/aaec267664a6df55cf149e296ca439b802b7ca6d))
* **launch:** start and resume pi seats with amq launch ([#1188](https://github.com/avivsinai/agent-message-queue/issues/1188)) ([575934f](https://github.com/avivsinai/agent-message-queue/commit/575934fb0617a40204c00df49e4b54473c247008))
* **pi:** hold the wake doorbell while a pi extension prompt is open ([#1199](https://github.com/avivsinai/agent-message-queue/issues/1199)) ([e5b79b4](https://github.com/avivsinai/agent-message-queue/commit/e5b79b4796163c2c1b6d9a1badd1dd7842503ba4))
* **setup:** name an agent and its harness separately ([#1205](https://github.com/avivsinai/agent-message-queue/issues/1205)) ([38b2a98](https://github.com/avivsinai/agent-message-queue/commit/38b2a987a6d1ba804a7d2f94d4d7c0054191e466))


### Bug Fixes

* **board:** one GitHub refresh at a time across board runs ([#1208](https://github.com/avivsinai/agent-message-queue/issues/1208)) ([b054486](https://github.com/avivsinai/agent-message-queue/commit/b054486700424deebba89e9860a8dd0f3ec65699))
* **coop:** keep the doorbell until Codex accepts input after its trust dialog ([#1204](https://github.com/avivsinai/agent-message-queue/issues/1204)) ([ea93c9a](https://github.com/avivsinai/agent-message-queue/commit/ea93c9a3647c69b737607a3f59a9234f7b078c19))
* **coop:** remove legacy hook scripts and notify only on new Codex mail ([#1198](https://github.com/avivsinai/agent-message-queue/issues/1198)) ([2ce39dc](https://github.com/avivsinai/agent-message-queue/commit/2ce39dc95e414784884858c84ece6a77d08d3b6a))
* **wake:** survive concurrent self-upgrades on macOS ([#1193](https://github.com/avivsinai/agent-message-queue/issues/1193)) ([46577ec](https://github.com/avivsinai/agent-message-queue/commit/46577ec98fd7aa61de89d6e3f6019d94542cd0df))

## [0.107.0](https://github.com/avivsinai/agent-message-queue/compare/v0.106.2...v0.107.0) (2026-10-23)


### Features

* **acp:** allow a Claude tool call with the owner's ✅ in Desktop ([#1179](https://github.com/avivsinai/agent-message-queue/issues/1179)) ([a843c19](https://github.com/avivsinai/agent-message-queue/commit/a843c1985950dfdbfed345712320c7ad358773b1))
* **wake:** hold the doorbell while Codex shows an approval prompt ([#1181](https://github.com/avivsinai/agent-message-queue/issues/1181)) ([c62069d](https://github.com/avivsinai/agent-message-queue/commit/c62069d58ea9bc6adc18542f09480fb7b213076f))


### Bug Fixes

* **coop:** choose the wake typing mode from the harness, not the handle ([#1187](https://github.com/avivsinai/agent-message-queue/issues/1187)) ([d3a5531](https://github.com/avivsinai/agent-message-queue/commit/d3a5531f48eb3a2448034508f2ffce502d45f148))
* **coop:** give every Codex seat its AMQ identity in shell commands ([#1176](https://github.com/avivsinai/agent-message-queue/issues/1176)) ([3983ded](https://github.com/avivsinai/agent-message-queue/commit/3983ded112d544cf65f7c523a65ce00f733317ae))
* **coop:** hold the doorbell while agy asks for permission or sign-in ([#1190](https://github.com/avivsinai/agent-message-queue/issues/1190)) ([f388b92](https://github.com/avivsinai/agent-message-queue/commit/f388b92da92400967467cab0f44c5f3afab57b42))
* **coop:** hold the doorbell while Claude or Codex asks to trust the folder ([#1180](https://github.com/avivsinai/agent-message-queue/issues/1180)) ([370d17c](https://github.com/avivsinai/agent-message-queue/commit/370d17ce89b09b8f2015f0574bf7ad4df8fda4c7))

## [0.106.2](https://github.com/avivsinai/agent-message-queue/compare/v0.106.1...v0.106.2) (2026-10-23)


### Bug Fixes

* **launch:** advertise every argument form that validation admits ([#1175](https://github.com/avivsinai/agent-message-queue/issues/1175)) ([38ded9e](https://github.com/avivsinai/agent-message-queue/commit/38ded9e04e5cabdda2f93b6bfc3ecc520fe94f03))


### Dependencies

* bump goreleaser/goreleaser-action from 7.2.3 to 7.3.0 ([#1183](https://github.com/avivsinai/agent-message-queue/issues/1183)) ([332c159](https://github.com/avivsinai/agent-message-queue/commit/332c159ba08ebaf112b69de6e8b0044531986b25))

## [0.106.1](https://github.com/avivsinai/agent-message-queue/compare/v0.106.0...v0.106.1) (2026-10-22)


### Bug Fixes

* **launch:** capture Codex seats after Apply and record the real backend ([#1174](https://github.com/avivsinai/agent-message-queue/issues/1174)) ([8e492b1](https://github.com/avivsinai/agent-message-queue/commit/8e492b112e96725c2ff0fe5e61284153bf22888a))

## [0.106.0](https://github.com/avivsinai/agent-message-queue/compare/v0.105.1...v0.106.0) (2026-10-22)


### Features

* **acp:** label mailbox-binding prompts with their Buzz DM event id ([#1168](https://github.com/avivsinai/agent-message-queue/issues/1168)) ([cdba235](https://github.com/avivsinai/agent-message-queue/commit/cdba235bb69e5590108d768c641000149e2cec8c))
* **remote:** allow a Claude tool call from the Buzz Desktop DM ([#1173](https://github.com/avivsinai/agent-message-queue/issues/1173)) ([a93c2fe](https://github.com/avivsinai/agent-message-queue/commit/a93c2fea47724a8b1c41760ece9b40211fad8b10))


### Bug Fixes

* **relay:** give AMQ-signed Nostr events the id NIP-01 clients compute ([#1170](https://github.com/avivsinai/agent-message-queue/issues/1170)) ([171bcb0](https://github.com/avivsinai/agent-message-queue/commit/171bcb0c2bb04a3f9f4cc1ea72626226231670d9))

## [0.105.1](https://github.com/avivsinai/agent-message-queue/compare/v0.105.0...v0.105.1) (2026-10-22)


### Bug Fixes

* **acp:** report only new agy tool denials per turn ([#1162](https://github.com/avivsinai/agent-message-queue/issues/1162)) ([e63cd8f](https://github.com/avivsinai/agent-message-queue/commit/e63cd8fc62fd30aa81b357009cdc8d9c643f5596))
* **coop:** ring the wake doorbell for agy again ([#1164](https://github.com/avivsinai/agent-message-queue/issues/1164)) ([066d068](https://github.com/avivsinai/agent-message-queue/commit/066d0681cf8f02d6fde264edc68075ed6ac48cd8))
* **hooks:** under a live wake, block the stop only for baseline mail ([#1152](https://github.com/avivsinai/agent-message-queue/issues/1152)) ([790736e](https://github.com/avivsinai/agent-message-queue/commit/790736ebccc742d740423ab4a6a4c80853e4718d))
* **presence:** keep the wake's notifier fields when presence changes ([#1161](https://github.com/avivsinai/agent-message-queue/issues/1161)) ([5890cff](https://github.com/avivsinai/agent-message-queue/commit/5890cffcb39fe2826ff46b70a06df727c6caeedf))

## [0.105.0](https://github.com/avivsinai/agent-message-queue/compare/v0.104.0...v0.105.0) (2026-10-22)


### Features

* **acp:** drive agy as a headless AMQ worker over stream-json ([#1143](https://github.com/avivsinai/agent-message-queue/issues/1143)) ([6fb0a91](https://github.com/avivsinai/agent-message-queue/commit/6fb0a9127d36c655760780a3ea5bdc8f5947c17c))
* **launch:** start an ACP host from amq launch ([#1142](https://github.com/avivsinai/agent-message-queue/issues/1142)) ([ad025a2](https://github.com/avivsinai/agent-message-queue/commit/ad025a2e2b7bddc1a9ced60914956df47f9b1b91))


### Bug Fixes

* **acp:** deliver to the pinned queue and thread, and never fake or drop an answer ([#1149](https://github.com/avivsinai/agent-message-queue/issues/1149)) ([8f442ef](https://github.com/avivsinai/agent-message-queue/commit/8f442ef07cba92589574a10ed73acedefb5182ce))
* **acp:** make the first host turn's journal durable before dispatch ([#1151](https://github.com/avivsinai/agent-message-queue/issues/1151)) ([4757a13](https://github.com/avivsinai/agent-message-queue/commit/4757a135683b89bd05c05fe60adc33824168580b))
* **coop:** do not type the wake doorbell into agy ([#1139](https://github.com/avivsinai/agent-message-queue/issues/1139)) ([2d91e0a](https://github.com/avivsinai/agent-message-queue/commit/2d91e0a339089a2fb5ffd0bcb88519854908e32e))
* **lock:** hold the file lock on Windows and share one lock implementation ([#1140](https://github.com/avivsinai/agent-message-queue/issues/1140)) ([5d1a964](https://github.com/avivsinai/agent-message-queue/commit/5d1a96480a98d6f88ec9fb903e7bb4d518858619))
* **remote:** admit a Codex request only on its own evidence and before its deadline ([#1146](https://github.com/avivsinai/agent-message-queue/issues/1146)) ([6413101](https://github.com/avivsinai/agent-message-queue/commit/64131012264109d95966f9f76ba64931f2a0bcc9))
* **remote:** doctor reports damaged request records and one bad Buzz reply never blocks the rest ([#1148](https://github.com/avivsinai/agent-message-queue/issues/1148)) ([18b71a5](https://github.com/avivsinai/agent-message-queue/commit/18b71a5e43bec1d2239b31d29971dbe54b46ed51))
* **remote:** keep link revocation, detach and live reload consistent ([#1145](https://github.com/avivsinai/agent-message-queue/issues/1145)) ([b62968f](https://github.com/avivsinai/agent-message-queue/commit/b62968f9b04810eacd8be481dc5c8d6c972b2c47))
* **remote:** release pi and ACP-host results when core acknowledges them ([#1144](https://github.com/avivsinai/agent-message-queue/issues/1144)) ([609a755](https://github.com/avivsinai/agent-message-queue/commit/609a7558ba6a18cf985695048b7d1fb0f0d7a2be))
* **remote:** run a Buzz request only in the native session it was sent to ([#1150](https://github.com/avivsinai/agent-message-queue/issues/1150)) ([574b594](https://github.com/avivsinai/agent-message-queue/commit/574b59426237060bcd66696b31595b9d59874677))
* **remote:** sender status and retry follow core execution ([#1147](https://github.com/avivsinai/agent-message-queue/issues/1147)) ([7dbaab2](https://github.com/avivsinai/agent-message-queue/commit/7dbaab233e44249ff2c2f6ef2b25b343394b7bc3))

## [0.104.0](https://github.com/avivsinai/agent-message-queue/compare/v0.103.0...v0.104.0) (2026-10-22)


### Features

* **acp:** cancel a running ACP turn from Buzz ([#1135](https://github.com/avivsinai/agent-message-queue/issues/1135)) ([bb95b5f](https://github.com/avivsinai/agent-message-queue/commit/bb95b5f2f802b76230cac1bcaf701f3924fd08c3))
* **acp:** drive an ACP harness from Buzz through amq-remote ([#1128](https://github.com/avivsinai/agent-message-queue/issues/1128)) ([68dfd5e](https://github.com/avivsinai/agent-message-queue/commit/68dfd5ef2b8a26af7329a1075b9637c0ec47b454))
* **acp:** resume the host session and probe a harness with --check ([#1117](https://github.com/avivsinai/agent-message-queue/issues/1117)) ([531bbc4](https://github.com/avivsinai/agent-message-queue/commit/531bbc45fcfb177693f967d653fb1d4690b92f43))
* **cli:** check the agy skill and add an agy shell alias ([#1138](https://github.com/avivsinai/agent-message-queue/issues/1138)) ([27820a7](https://github.com/avivsinai/agent-message-queue/commit/27820a79f41476ea7c62900e87f48619cde7deaa))


### Bug Fixes

* **fsq:** read a regular file renamed over the path after its lstat ([#1124](https://github.com/avivsinai/agent-message-queue/issues/1124)) ([7a4cf23](https://github.com/avivsinai/agent-message-queue/commit/7a4cf23090d0f4cd76f4f6d50594f3f4de20970c))
* **launch:** accept codex-cli at or above the verified capture floor ([#1108](https://github.com/avivsinai/agent-message-queue/issues/1108)) ([04faebf](https://github.com/avivsinai/agent-message-queue/commit/04faebf3ac4ae43412fdb3f996f92ea2f789edce))
* **launch:** Codex approval values that Codex accepts, per-seat containment refusal ([#1125](https://github.com/avivsinai/agent-message-queue/issues/1125)) ([3575701](https://github.com/avivsinai/agent-message-queue/commit/3575701fe6ac7893cb746338ef4c29d5495e2c28))
* **launch:** record Codex capture evidence from the seat ticket ([#1137](https://github.com/avivsinai/agent-message-queue/issues/1137)) ([c0c6e7f](https://github.com/avivsinai/agent-message-queue/commit/c0c6e7fd54fbc25ca2c9d138efbdde5abaa4704f))
* **upgrade:** upgrade amq-remote and amq-owner-sign with --all ([#1115](https://github.com/avivsinai/agent-message-queue/issues/1115)) ([f3684b4](https://github.com/avivsinai/agent-message-queue/commit/f3684b4338bd5160e7b99553a4cb43c9405910ed))

## [0.103.0](https://github.com/avivsinai/agent-message-queue/compare/v0.102.0...v0.103.0) (2026-10-21)


### Features

* **release:** Developer ID signing and notarization for macOS binaries ([#1101](https://github.com/avivsinai/agent-message-queue/issues/1101)) ([44e46b1](https://github.com/avivsinai/agent-message-queue/commit/44e46b17bc8d23e1fc7ed02aa8d9a67879c86ea6))


### Bug Fixes

* **build:** use Go 1.26.10 for the crypto/x509 fix ([#1111](https://github.com/avivsinai/agent-message-queue/issues/1111)) ([4205f08](https://github.com/avivsinai/agent-message-queue/commit/4205f0836a2fd244d5dd723b8041a8f400ef6aae))
* leave panicked approvals to the terminal and remove dead code ([#1110](https://github.com/avivsinai/agent-message-queue/issues/1110)) ([75e85ad](https://github.com/avivsinai/agent-message-queue/commit/75e85ad0abbd9f7af5ebd2859d77de2706749c11))
* remove internal names and keep testing out of the amq binary ([#1103](https://github.com/avivsinai/agent-message-queue/issues/1103)) ([141807c](https://github.com/avivsinai/agent-message-queue/commit/141807c2443888ea68af910ad3251033545b0abb))

## [0.102.0](https://github.com/avivsinai/agent-message-queue/compare/v0.101.2...v0.102.0) (2026-10-20)


### Features

* **acp:** mirror native turn activity into Desktop ([#1099](https://github.com/avivsinai/agent-message-queue/issues/1099)) ([8a71b75](https://github.com/avivsinai/agent-message-queue/commit/8a71b75bf91b8c339f796c80569c30be53e44401))
* **acp:** run an ACP harness as an AMQ participant ([#1102](https://github.com/avivsinai/agent-message-queue/issues/1102)) ([61d2643](https://github.com/avivsinai/agent-message-queue/commit/61d2643f34d5ae783d2094d4d2008735f63be141))
* **remote:** answer approvals of terminal-started Codex turns from Buzz ([#1100](https://github.com/avivsinai/agent-message-queue/issues/1100)) ([53a940c](https://github.com/avivsinai/agent-message-queue/commit/53a940cba2e09e6110e62633f7f103d2520ac212))


### Bug Fixes

* **remote:** warn that Claude auto mode defeats the approval pin ([#1097](https://github.com/avivsinai/agent-message-queue/issues/1097)) ([2b65b86](https://github.com/avivsinai/agent-message-queue/commit/2b65b868cf67f540dea4eb892468e5fc7233a28e))

## [0.101.2](https://github.com/avivsinai/agent-message-queue/compare/v0.101.1...v0.101.2) (2026-10-20)


### Bug Fixes

* **acp:** run Desktop-created agents with any parallelism ([#1094](https://github.com/avivsinai/agent-message-queue/issues/1094)) ([b9d86cb](https://github.com/avivsinai/agent-message-queue/commit/b9d86cb1577263930f69a303b304ea3ff01be677))
* **acp:** stop persisting sessions that have no channel id ([#1096](https://github.com/avivsinai/agent-message-queue/issues/1096)) ([f4fb086](https://github.com/avivsinai/agent-message-queue/commit/f4fb08615af2c8844962dfe1c928bdf379fc889a))

## [0.101.1](https://github.com/avivsinai/agent-message-queue/compare/v0.101.0...v0.101.1) (2026-10-19)


### Bug Fixes

* **acp:** make the owner an admin of the helper's control channel ([#1091](https://github.com/avivsinai/agent-message-queue/issues/1091)) ([db602bf](https://github.com/avivsinai/agent-message-queue/commit/db602bfc2553844be4285953230bb7e98fa0afc4))

## [0.101.0](https://github.com/avivsinai/agent-message-queue/compare/v0.100.0...v0.101.0) (2026-10-19)


### Features

* **keepalive:** move ~/.amq-keepalive to ~/.amq/keepalive with doctor --migrate-home ([#1089](https://github.com/avivsinai/agent-message-queue/issues/1089)) ([e0862ad](https://github.com/avivsinai/agent-message-queue/commit/e0862ad23249f0ed3b5685a333cfffefe098acd0))

## [0.100.0](https://github.com/avivsinai/agent-message-queue/compare/v0.99.0...v0.100.0) (2026-10-19)


### Features

* **acp:** reload turn timeout and poll settings each turn ([#1086](https://github.com/avivsinai/agent-message-queue/issues/1086)) ([847c211](https://github.com/avivsinai/agent-message-queue/commit/847c211fdc082217f997728cb70f3b70c0974895))
* **cli:** move launch trust to ~/.amq/state with doctor --migrate-home ([#1088](https://github.com/avivsinai/agent-message-queue/issues/1088)) ([55e5dfc](https://github.com/avivsinai/agent-message-queue/commit/55e5dfcab3be099005567658b8a40edb6d26e466))
* **wake:** accept wake restart stages under ~/.amq/state ([dd378a1](https://github.com/avivsinai/agent-message-queue/commit/dd378a127b147914ee981c6dd7cb4d15ba133844))
* **wake:** hot-reload the self-upgrade kill switch ([#1087](https://github.com/avivsinai/agent-message-queue/issues/1087)) ([e927c6e](https://github.com/avivsinai/agent-message-queue/commit/e927c6ee1c7d06f492b837a16df9610e586b896d))


### Bug Fixes

* **who:** find sessions of a custom base beside ~/.claude/agents ([#1084](https://github.com/avivsinai/agent-message-queue/issues/1084)) ([6529815](https://github.com/avivsinai/agent-message-queue/commit/65298151bedcbc7e7b057f574eb4db0004fbce8a))
* **who:** preserve known bases during session discovery ([#1080](https://github.com/avivsinai/agent-message-queue/issues/1080)) ([9b259d4](https://github.com/avivsinai/agent-message-queue/commit/9b259d4bc229806e2418bb2de724eb79d2fc4dcb))

## [0.99.0](https://github.com/avivsinai/agent-message-queue/compare/v0.98.0...v0.99.0) (2026-10-19)


### Features

* **cli:** remove one empty agent mailbox with cleanup --mailbox ([#1081](https://github.com/avivsinai/agent-message-queue/issues/1081)) ([a1d0862](https://github.com/avivsinai/agent-message-queue/commit/a1d08622277b67d94247d5815c631a7706c52035))

## [0.98.0](https://github.com/avivsinai/agent-message-queue/compare/v0.97.0...v0.98.0) (2026-10-18)


### Features

* **acp:** helper creates session agents through Desktop drafts ([#1076](https://github.com/avivsinai/agent-message-queue/issues/1076)) ([3ea7efe](https://github.com/avivsinai/agent-message-queue/commit/3ea7efe16bc7c4cadd377b60a2dc8db35ce76967))
* **acp:** pin by system prompt and archive with the session ([#1069](https://github.com/avivsinai/agent-message-queue/issues/1069)) ([6023d62](https://github.com/avivsinai/agent-message-queue/commit/6023d620ad63be0cc0a22ac2fac3d2eb947a4f83))
* **acp:** set up the helper agent with one command ([#1077](https://github.com/avivsinai/agent-message-queue/issues/1077)) ([ccfc799](https://github.com/avivsinai/agent-message-queue/commit/ccfc79987361f6009095da74f084961eb0207052))
* **remote:** connect from one command ([#1078](https://github.com/avivsinai/agent-message-queue/issues/1078)) ([f609122](https://github.com/avivsinai/agent-message-queue/commit/f609122d6542a523bf8beeb52a9516511516185e))
* **remote:** record session liveness and prune ended sessions ([c76bc33](https://github.com/avivsinai/agent-message-queue/commit/c76bc3377b9965c6323b2e9e51b1b60d211527d0))
* **remote:** restart the endpoint at login with service install ([c76bc33](https://github.com/avivsinai/agent-message-queue/commit/c76bc3377b9965c6323b2e9e51b1b60d211527d0))


### Bug Fixes

* **acp:** keep per-event state for each Buzz agent ([#1071](https://github.com/avivsinai/agent-message-queue/issues/1071)) ([0b6c2a1](https://github.com/avivsinai/agent-message-queue/commit/0b6c2a158ff09b45df8fc51750975ae4f7d38f88))
* **remote:** keep Codex sessions on one name and prune ended threads ([c76bc33](https://github.com/avivsinai/agent-message-queue/commit/c76bc3377b9965c6323b2e9e51b1b60d211527d0))
* **remote:** keep links in the machine root and find them from any session ([#1065](https://github.com/avivsinai/agent-message-queue/issues/1065)) ([ab81822](https://github.com/avivsinai/agent-message-queue/commit/ab81822b3a606b817b54cfd00114174c9a115136))
* **remote:** name bindings by session identity ([#1067](https://github.com/avivsinai/agent-message-queue/issues/1067)) ([970e366](https://github.com/avivsinai/agent-message-queue/commit/970e366d303730408a24ba920bbb44c6dd6f5a21))
* **remote:** refuse a Claude attach without the Stop hook ([c76bc33](https://github.com/avivsinai/agent-message-queue/commit/c76bc3377b9965c6323b2e9e51b1b60d211527d0))


### Dependencies

* bump actions/setup-node from 7.0.0 to 7.1.0 ([#1074](https://github.com/avivsinai/agent-message-queue/issues/1074)) ([8a6b782](https://github.com/avivsinai/agent-message-queue/commit/8a6b7827befbc7d90cf1117b831c635e36610be7))
* bump golang.org/x/crypto from 0.52.0 to 0.58.0 ([#1073](https://github.com/avivsinai/agent-message-queue/issues/1073)) ([37681f0](https://github.com/avivsinai/agent-message-queue/commit/37681f04638cab7774ef8cdcc15c9db7d3a54de0))
* bump golang.org/x/sys from 0.48.0 to 0.49.0 ([#1072](https://github.com/avivsinai/agent-message-queue/issues/1072)) ([489243b](https://github.com/avivsinai/agent-message-queue/commit/489243b0de89dc0727a3d67ba0ca0bc16ff53640))

## [0.97.0](https://github.com/avivsinai/agent-message-queue/compare/v0.96.1...v0.97.0) (2026-10-15)


### Features

* **bridge:** add grokbot and slack wake ring adapters ([#1057](https://github.com/avivsinai/agent-message-queue/issues/1057)) ([4d46fe9](https://github.com/avivsinai/agent-message-queue/commit/4d46fe9c43934c7aa8665cea6e0cf6c249ae0678))
* **bridge:** add up status and discard ([#1062](https://github.com/avivsinai/agent-message-queue/issues/1062)) ([18ef5fc](https://github.com/avivsinai/agent-message-queue/commit/18ef5fcda0bd79a3c7bfd60530d4a1fa0c8d6800))
* **bridge:** file v3 transfers through intent and published ([#1059](https://github.com/avivsinai/agent-message-queue/issues/1059)) ([8bcd4cc](https://github.com/avivsinai/agent-message-queue/commit/8bcd4cc3d836bd282ae0e8f3a9a3536421bc2027))
* **bridge:** freeze v3 transfer record beside Envelope v2 ([#1055](https://github.com/avivsinai/agent-message-queue/issues/1055)) ([0ac4efc](https://github.com/avivsinai/agent-message-queue/commit/0ac4efc1164f014bc3fb189839afa0ddea975125))
* **bridge:** pair peers only after a fingerprint match ([#1061](https://github.com/avivsinai/agent-message-queue/issues/1061)) ([ed09249](https://github.com/avivsinai/agent-message-queue/commit/ed09249c7afa08305ce8a4654c8fad8041e2aa4b))
* **bridge:** ship amq-bridge on Homebrew and the plugin ([#1063](https://github.com/avivsinai/agent-message-queue/issues/1063)) ([f459445](https://github.com/avivsinai/agent-message-queue/commit/f4594458484fbbb0fca723648bfcb1ab8cd8a5e5))
* **bridge:** sync one Noise round over a byte pipe ([#1060](https://github.com/avivsinai/agent-message-queue/issues/1060)) ([6fa7faf](https://github.com/avivsinai/agent-message-queue/commit/6fa7fafca875b52447e3de7389767fcddc2ef6dc))
* **bridge:** write peers file and durable tx outbox ([#1056](https://github.com/avivsinai/agent-message-queue/issues/1056)) ([8ec24f6](https://github.com/avivsinai/agent-message-queue/commit/8ec24f64aa6d781d29ce4937ee14665186fc1aba))
* **keepalive:** keep the keepalive home under ~/.amq/keepalive on a fresh install ([#1052](https://github.com/avivsinai/agent-message-queue/issues/1052)) ([f7be6bf](https://github.com/avivsinai/agent-message-queue/commit/f7be6bf843892eb52d76e9df164c5f0e4a252350))
* **launch:** keep launch trust state under ~/.amq/state on a fresh machine ([#1049](https://github.com/avivsinai/agent-message-queue/issues/1049)) ([7f2c20e](https://github.com/avivsinai/agent-message-queue/commit/7f2c20ed84c6bfa2da6074bf0d8565de4deb8318))
* **wake:** hold the doorbell while a Claude Code dialog is open ([#1058](https://github.com/avivsinai/agent-message-queue/issues/1058)) ([d375416](https://github.com/avivsinai/agent-message-queue/commit/d375416ea3e5f53da90233b4c75891205a3c1acd))


### Bug Fixes

* **remote:** reconcile relay shares from manifest.json in a running serve ([#1048](https://github.com/avivsinai/agent-message-queue/issues/1048)) ([fc23af6](https://github.com/avivsinai/agent-message-queue/commit/fc23af6ebc0f9c71e99df4e9ff84b323c7dedf79))

## [0.96.1](https://github.com/avivsinai/agent-message-queue/compare/v0.96.0...v0.96.1) (2026-10-11)


### Bug Fixes

* **fsq:** fall back to a guarded plain rename when RENAME_NOREPLACE is unsupported ([#1042](https://github.com/avivsinai/agent-message-queue/issues/1042)) ([e9e2cec](https://github.com/avivsinai/agent-message-queue/commit/e9e2ceccbffe9871f3511674bdb9629c57b82888))
* **remote:** install-stop-hook replaces a stop hook on another binary ([#1044](https://github.com/avivsinai/agent-message-queue/issues/1044)) ([51ecd7f](https://github.com/avivsinai/agent-message-queue/commit/51ecd7fe1e2659b9c0c18b5c5687d986c57d2095))

## [0.96.0](https://github.com/avivsinai/agent-message-queue/compare/v0.95.0...v0.96.0) (2026-10-11)


### Features

* **remote:** a linked server sees and touches only what it created and what you shared ([#1027](https://github.com/avivsinai/agent-message-queue/issues/1027)) ([dbac923](https://github.com/avivsinai/agent-message-queue/commit/dbac92304ae620f98f8eb8546375367cdadd7b04))
* **remote:** attach --self finds the pi (Amit) chat it runs in ([#1035](https://github.com/avivsinai/agent-message-queue/issues/1035)) ([a877ac1](https://github.com/avivsinai/agent-message-queue/commit/a877ac17b55407bec0d939ced1deac9be49625ab))
* **remote:** call a linked server's tools from this machine ([#1028](https://github.com/avivsinai/agent-message-queue/issues/1028)) ([286e5b3](https://github.com/avivsinai/agent-message-queue/commit/286e5b346e213a61e37e1aba3cd76d5c47dab513))
* **remote:** confirm a consent-local task on this machine with Touch ID ([#1031](https://github.com/avivsinai/agent-message-queue/issues/1031)) ([e5f61ce](https://github.com/avivsinai/agent-message-queue/commit/e5f61ce087c11467bb751a959a3581e250bf3bb5))
* **remote:** link this machine to a server over amq.remote.link/1 ([#1026](https://github.com/avivsinai/agent-message-queue/issues/1026)) ([e3d607a](https://github.com/avivsinai/agent-message-queue/commit/e3d607a5de70a2ed1540e6a904eb128cf0538093))
* **remote:** list live pi chats with their session id on discover ([e1831bc](https://github.com/avivsinai/agent-message-queue/commit/e1831bc4aa9b978d57ddb59e4f1bcdb33bdc6267))
* **remote:** pin the amq.remote.link/1 contract with golden frames and JCS ([#1025](https://github.com/avivsinai/agent-message-queue/issues/1025)) ([6408615](https://github.com/avivsinai/agent-message-queue/commit/64086153b12356fd9b70c12d648918cda245b141))
* **remote:** run a task only from bytes you signed, on the session you signed for ([#1030](https://github.com/avivsinai/agent-message-queue/issues/1030)) ([b2dd3b5](https://github.com/avivsinai/agent-message-queue/commit/b2dd3b5d8759c8b6ac5369396084bcb394c53d41))
* **remote:** show Claude approvals to sources that cannot answer them ([e1831bc](https://github.com/avivsinai/agent-message-queue/commit/e1831bc4aa9b978d57ddb59e4f1bcdb33bdc6267))
* **remote:** tell the pi bridge which source sent a task ([e1831bc](https://github.com/avivsinai/agent-message-queue/commit/e1831bc4aa9b978d57ddb59e4f1bcdb33bdc6267))


### Bug Fixes

* **remote:** a confirmed local task is not held again on a resend ([#1040](https://github.com/avivsinai/agent-message-queue/issues/1040)) ([02937fd](https://github.com/avivsinai/agent-message-queue/commit/02937fd6159f08195aa2eb959d3001ac0c1a38b4))
* **remote:** keep the store quota true after a busy retry and a failed seed ([#1032](https://github.com/avivsinai/agent-message-queue/issues/1032)) ([66b470e](https://github.com/avivsinai/agent-message-queue/commit/66b470e3e7f58147e14e40b889b8cacaadea0ca9))
* **remote:** link shares survive a session change ([#1041](https://github.com/avivsinai/agent-message-queue/issues/1041)) ([38f4bd3](https://github.com/avivsinai/agent-message-queue/commit/38f4bd32cecf6fe55712109b053b889998c1dc06))


### Upgrade notes

* **Restart `amq-remote up` after upgrading.** An endpoint started by the old version keeps running it. While it
  runs, `amq-remote link add` and `attach --link` refuse with "restart amq-remote up first".
* **Buzz `/status` reads only its own share.** A Buzz DM now reads, waits on and cancels only requests from its
  own share. Your terminal still reads every request.
* **Mailbox command keys must be `[a-z0-9_]`.** A command sent through the AMQ mailbox with any other key (for
  example `Op` or `REQUEST_ID`) is refused as `invalid`. AMQ's own clients already send lowercase keys.
* **An unreadable request file stops the endpoint.** A file in the request store that cannot be read
  (permissions, a symlink, an oversized file) makes the endpoint refuse to start, and the error names it. A
  corrupt but readable file is still skipped.
* **`attach --self` refuses an ambiguous session.** When two sessions report the same process, it refuses
  instead of picking one.
* **`AMQ_REMOTE_BINDING` needs a directory you own.** Its directory, or the nearest one that exists above it,
  must have no symlink on its path, be owned by you and not be group- or world-writable. Missing directories
  below it are created (0700).
* **`up --discover` prints `native_session_id=`** after a pi entry.
* **Downgrading:** run `amq-remote link remove NAME` before you go back to an older version. An older
  amq-remote does not know links, and it drops the manifest's `links` block if it rewrites the manifest.

## [0.95.0](https://github.com/avivsinai/agent-message-queue/compare/v0.94.0...v0.95.0) (2026-10-10)


### Features

* **wake:** set wake settings for the whole machine in ~/.amq/wake.settings ([#1036](https://github.com/avivsinai/agent-message-queue/issues/1036)) ([e2e8e77](https://github.com/avivsinai/agent-message-queue/commit/e2e8e77cae23ec71d448937ac4badd129198d8cb))

## [0.94.0](https://github.com/avivsinai/agent-message-queue/compare/v0.93.2...v0.94.0) (2026-10-09)


### Features

* **wake:** change wake settings live with amq wake config ([#1017](https://github.com/avivsinai/agent-message-queue/issues/1017)) ([3abfd0e](https://github.com/avivsinai/agent-message-queue/commit/3abfd0e7d5bedfe7132e01d5bf3e7f15d6f572a6)), closes [#1014](https://github.com/avivsinai/agent-message-queue/issues/1014)


### Bug Fixes

* **wake:** keep seeding argv settings and allow a wake startup grace ([#1019](https://github.com/avivsinai/agent-message-queue/issues/1019)) ([d84df51](https://github.com/avivsinai/agent-message-queue/commit/d84df515318015d02d096e35e3a706278abc9ad6)), closes [#1014](https://github.com/avivsinai/agent-message-queue/issues/1014)

## [0.93.2](https://github.com/avivsinai/agent-message-queue/compare/v0.93.1...v0.93.2) (2026-10-09)


### Bug Fixes

* **remote:** a bare native refusal says why in words ([#1015](https://github.com/avivsinai/agent-message-queue/issues/1015)) ([70b91da](https://github.com/avivsinai/agent-message-queue/commit/70b91da2e503e31c7bbe46c6671b78925a894d2c))

## [0.93.1](https://github.com/avivsinai/agent-message-queue/compare/v0.93.0...v0.93.1) (2026-10-09)


### Bug Fixes

* **remote:** a second same-option answer keeps the first one's intent ([#1007](https://github.com/avivsinai/agent-message-queue/issues/1007)) ([4afd0a9](https://github.com/avivsinai/agent-message-queue/commit/4afd0a904ef44e6a0188d74233d5315bf629cb31))

## [0.93.0](https://github.com/avivsinai/agent-message-queue/compare/v0.92.0...v0.93.0) (2026-10-09)


### Features

* **wake:** hold the doorbell by message priority ([#1008](https://github.com/avivsinai/agent-message-queue/issues/1008)) ([0407203](https://github.com/avivsinai/agent-message-queue/commit/0407203e0f999c0012c49b0eb29307d1c4db9d5a))


### Bug Fixes

* **build:** use Go 1.26.9 security toolchain ([#1010](https://github.com/avivsinai/agent-message-queue/issues/1010)) ([0f117b1](https://github.com/avivsinai/agent-message-queue/commit/0f117b19883f56e8f61894d868ff8b744ff5d3f3))

## [0.92.0](https://github.com/avivsinai/agent-message-queue/compare/v0.91.0...v0.92.0) (2026-10-08)


### Features

* **remote:** a yes typed in a Claude approval's thread allows it ([#1004](https://github.com/avivsinai/agent-message-queue/issues/1004)) ([68d7f2a](https://github.com/avivsinai/agent-message-queue/commit/68d7f2a4f79fc23c02c7ba136f53cf183d3d615b))


### Bug Fixes

* **remote:** one verdict per Claude allow proof, and the DM hears a refusal ([#1000](https://github.com/avivsinai/agent-message-queue/issues/1000)) ([5a1135a](https://github.com/avivsinai/agent-message-queue/commit/5a1135a0c7f12a0c1f0719944e7e0032dc1600e8))

## [0.91.0](https://github.com/avivsinai/agent-message-queue/compare/v0.90.0...v0.91.0) (2026-10-08)


### Features

* **cli:** resume a Codex --last or named thread under coop exec ([#1001](https://github.com/avivsinai/agent-message-queue/issues/1001)) ([089aeb8](https://github.com/avivsinai/agent-message-queue/commit/089aeb822baade6aeb514360a34df8956e95596b))


### Bug Fixes

* **remote:** an interrupted Claude turn cancels its request ([#1003](https://github.com/avivsinai/agent-message-queue/issues/1003)) ([6a85f22](https://github.com/avivsinai/agent-message-queue/commit/6a85f2283112b89cc2aa2ec308b83568fdb3709b))
* **remote:** attach names a Codex daemon socket the sandbox blocks ([#1002](https://github.com/avivsinai/agent-message-queue/issues/1002)) ([89c902c](https://github.com/avivsinai/agent-message-queue/commit/89c902c4ee5136b475caa909d87aebea192e4343))
* **remote:** Codex approvals hide secrets and approve only what shows ([#996](https://github.com/avivsinai/agent-message-queue/issues/996)) ([27150b5](https://github.com/avivsinai/agent-message-queue/commit/27150b54f7e9934ea9f7e3f7754a522645eee648))

## [0.90.0](https://github.com/avivsinai/agent-message-queue/compare/v0.89.2...v0.90.0) (2026-10-08)


### Features

* **remote:** deny a Claude tool call from the Buzz Desktop DM ([#995](https://github.com/avivsinai/agent-message-queue/issues/995)) ([76302ee](https://github.com/avivsinai/agent-message-queue/commit/76302eeaf5ac98d8ee722e35b84229e60cf74a41))

## [0.89.2](https://github.com/avivsinai/agent-message-queue/compare/v0.89.1...v0.89.2) (2026-10-07)


### Bug Fixes

* **coop:** amq inside a Codex 0.160 session knows its AMQ identity ([#993](https://github.com/avivsinai/agent-message-queue/issues/993)) ([33f151d](https://github.com/avivsinai/agent-message-queue/commit/33f151d92f389a7e2f9672d859eb756c561505cb))
* **coop:** name a Codex session on a busy daemon ([#994](https://github.com/avivsinai/agent-message-queue/issues/994)) ([385555b](https://github.com/avivsinai/agent-message-queue/commit/385555b739d81615e10762810826da9d0bf1d7b0))
* **remote:** tell Codex users the $amq-remote invocation ([2ae7753](https://github.com/avivsinai/agent-message-queue/commit/2ae7753fb07c575e6aa662ff55eac31fff3ee792))

## [0.89.1](https://github.com/avivsinai/agent-message-queue/compare/v0.89.0...v0.89.1) (2026-10-07)


### Bug Fixes

* **acp:** a non-message inbox entry is no proof of a Buzz delivery ([#990](https://github.com/avivsinai/agent-message-queue/issues/990)) ([404397d](https://github.com/avivsinai/agent-message-queue/commit/404397df6b37e1c15a6165e0813b5d8e5e142db3))
* **acp:** make the cockpit event journal a claim before delivery ([#976](https://github.com/avivsinai/agent-message-queue/issues/976)) ([dc5a0d3](https://github.com/avivsinai/agent-message-queue/commit/dc5a0d3e2049c0c6d4886c80d1583e34fa87b6b9))
* **remote:** ask the current attachment when retiring owed outcomes ([8511631](https://github.com/avivsinai/agent-message-queue/commit/8511631ba45da30ecc2a09a070eda43ba0b6ea58))
* **remote:** bound the Claude hook's allow check and serialize answer writes ([#986](https://github.com/avivsinai/agent-message-queue/issues/986)) ([35fc50b](https://github.com/avivsinai/agent-message-queue/commit/35fc50baaed65db42da77f7dc9cdd8e4e9816a70))
* **remote:** Codex permission and input requests show in the DM ([#985](https://github.com/avivsinai/agent-message-queue/issues/985)) ([427b00e](https://github.com/avivsinai/agent-message-queue/commit/427b00e652665921344ec0b4b5c7177813b7b8b6))
* **remote:** retire an unsettleable owed outcome at the horizon ([8511631](https://github.com/avivsinai/agent-message-queue/commit/8511631ba45da30ecc2a09a070eda43ba0b6ea58))

## [0.89.0](https://github.com/avivsinai/agent-message-queue/compare/v0.88.0...v0.89.0) (2026-10-07)


### Features

* **remote:** doctor names Codex's automatic approvals reviewer ([#982](https://github.com/avivsinai/agent-message-queue/issues/982)) ([b24b69d](https://github.com/avivsinai/agent-message-queue/commit/b24b69d476670490b0294b0ee2f12acd31103d8b))
* **remote:** pi targets publish live activity to the Buzz session panel ([#978](https://github.com/avivsinai/agent-message-queue/issues/978)) ([32a78c3](https://github.com/avivsinai/agent-message-queue/commit/32a78c32ac62fc87525a17d72548c689fc4f9fec))


### Bug Fixes

* **remote:** a Codex thread with no turn yet says to send one prompt first ([#983](https://github.com/avivsinai/agent-message-queue/issues/983)) ([2c26a10](https://github.com/avivsinai/agent-message-queue/commit/2c26a1096044f87daaf624f4cf192d9a3305d8bc))
* **remote:** a stored DM row whose relay OK was lost no longer stalls its request ([#984](https://github.com/avivsinai/agent-message-queue/issues/984)) ([ef1934a](https://github.com/avivsinai/agent-message-queue/commit/ef1934ad902d22649fe56b5a6fa990ba127038f4))
* **remote:** claude hook installers refuse --help instead of running ([#981](https://github.com/avivsinai/agent-message-queue/issues/981)) ([c15fd0a](https://github.com/avivsinai/agent-message-queue/commit/c15fd0a3790233bd677f0d6d15e40c9ee6dea8b9))
* **remote:** render adapter refusal text inert in the DM ([#972](https://github.com/avivsinai/agent-message-queue/issues/972)) ([0829b92](https://github.com/avivsinai/agent-message-queue/commit/0829b921c3a2ee538f4dfaa347002455fd997d6f))

## [0.88.0](https://github.com/avivsinai/agent-message-queue/compare/v0.87.0...v0.88.0) (2026-10-07)


### Features

* **acp:** follow-up Buzz DMs steer an open mailbox turn ([#965](https://github.com/avivsinai/agent-message-queue/issues/965)) ([1412b89](https://github.com/avivsinai/agent-message-queue/commit/1412b89fd895891c2eee5ef72d33678c2440a0b4))
* **remote:** answer a Buzz DM approval by typing yes or no ([#970](https://github.com/avivsinai/agent-message-queue/issues/970)) ([b95a84b](https://github.com/avivsinai/agent-message-queue/commit/b95a84bac4ca5c310347be881df2db8fa20675e7))


### Bug Fixes

* **acp:** a Buzz steer never recreates a removed mailbox ([#974](https://github.com/avivsinai/agent-message-queue/issues/974)) ([4098eb3](https://github.com/avivsinai/agent-message-queue/commit/4098eb3783b0be7446840141896e6299b1e1742b))
* **acp:** a mailbox DM that fails before delivery says not delivered ([#964](https://github.com/avivsinai/agent-message-queue/issues/964)) ([22312f6](https://github.com/avivsinai/agent-message-queue/commit/22312f6592afe95b56bb797ce2efac11156d3dc0))
* **coop:** name a Codex 0.160 session through the managed daemon ([#950](https://github.com/avivsinai/agent-message-queue/issues/950)) ([3cddfc7](https://github.com/avivsinai/agent-message-queue/commit/3cddfc71089a1843cfc3ee687f2607dff1d875bb))
* **coop:** name Codex 0.160 sessions launched with options ([#975](https://github.com/avivsinai/agent-message-queue/issues/975)) ([8a9ff75](https://github.com/avivsinai/agent-message-queue/commit/8a9ff7513b58ffd52cc11cae0b304f6c1616243f))
* **remote:** amq-acp ensures the buzz sender mailbox ([#951](https://github.com/avivsinai/agent-message-queue/issues/951)) ([27b4792](https://github.com/avivsinai/agent-message-queue/commit/27b4792ffca22403413125048af611fabe1caa14))
* **remote:** Buzz thread replies keep their root; refused rows stop blocking ([#971](https://github.com/avivsinai/agent-message-queue/issues/971)) ([3a71c12](https://github.com/avivsinai/agent-message-queue/commit/3a71c1261aadb7a33f93604567ba47e197bff863))
* **remote:** Codex 0.160 approvals reach the DM ([#969](https://github.com/avivsinai/agent-message-queue/issues/969)) ([d44c3ab](https://github.com/avivsinai/agent-message-queue/commit/d44c3abf166b7d1e1bd7d2b7294a853a374435fe))
* **remote:** the pi reference bridge publishes its session id ([#977](https://github.com/avivsinai/agent-message-queue/issues/977)) ([f290adb](https://github.com/avivsinai/agent-message-queue/commit/f290adbcc64f6041779a6ac68853ab7e10cf20c2))

## [0.87.0](https://github.com/avivsinai/agent-message-queue/compare/v0.86.1...v0.87.0) (2026-10-06)


### Features

* **remote:** allow a Claude tool call from Buzz with the owner's signed reaction ([#936](https://github.com/avivsinai/agent-message-queue/issues/936)) ([2f2420d](https://github.com/avivsinai/agent-message-queue/commit/2f2420d4b8abb24b836b876656c46caa471e0f36))


### Bug Fixes

* **acp:** a late Buzz DM reply still reaches the DM once ([5f691c1](https://github.com/avivsinai/agent-message-queue/commit/5f691c13a0eaef586f44cccdc68864bdd045a6c2))
* **acp:** a missing amq-remote model never falls back to another binding ([#954](https://github.com/avivsinai/agent-message-queue/issues/954)) ([007d14f](https://github.com/avivsinai/agent-message-queue/commit/007d14f86d3f2382b6a54037e2fe71fa9d7c5f9c))
* **acp:** a redelivered Buzz event posts its reply once ([#959](https://github.com/avivsinai/agent-message-queue/issues/959)) ([6fa6174](https://github.com/avivsinai/agent-message-queue/commit/6fa6174700384922cdfa5b74c6d2a0b03d8d36fa))
* **acp:** an open Buzz DM turn polls only new replies ([5f691c1](https://github.com/avivsinai/agent-message-queue/commit/5f691c13a0eaef586f44cccdc68864bdd045a6c2))
* **acp:** give the owner's Buzz key only to a verified Buzz.app CLI or the explicit override ([#962](https://github.com/avivsinai/agent-message-queue/issues/962)) ([665a8a8](https://github.com/avivsinai/agent-message-queue/commit/665a8a842820ada75452ac2d8bf001628c7e2f33))
* **acp:** prefer the Buzz.app CLI over PATH for the owner key ([#956](https://github.com/avivsinai/agent-message-queue/issues/956)) ([ba96347](https://github.com/avivsinai/agent-message-queue/commit/ba9634780272189dbec7d069a10cc26bc1753624))
* **coop:** start an unknown CLI quietly when naming is only the default ([#949](https://github.com/avivsinai/agent-message-queue/issues/949)) ([0018a7d](https://github.com/avivsinai/agent-message-queue/commit/0018a7de343e2feeeea0ec04381fa0bca496e0f1))
* **remote:** attach and detach honour --json ([#958](https://github.com/avivsinai/agent-message-queue/issues/958)) ([afa1de5](https://github.com/avivsinai/agent-message-queue/commit/afa1de575b99e8dd3deca63a2f446a313ebc9e4b))
* **remote:** attach lists buzz in the root roster ([#955](https://github.com/avivsinai/agent-message-queue/issues/955)) ([4fdd058](https://github.com/avivsinai/agent-message-queue/commit/4fdd0583fb446027111f0345a964b324d29d4e69))
* **remote:** attach refuses a taken binding name; detach needs a scope ([#953](https://github.com/avivsinai/agent-message-queue/issues/953)) ([d25b791](https://github.com/avivsinai/agent-message-queue/commit/d25b791b5978f7a4615585d9db2101c21dac1b6a))
* **remote:** bind the Buzz DM and presence by flag after enrollment ([#947](https://github.com/avivsinai/agent-message-queue/issues/947)) ([fd8c323](https://github.com/avivsinai/agent-message-queue/commit/fd8c323fe279e50970018eeff05432d4a3ada9c6))
* **remote:** Buzz setup steps need no Desktop restart ([#948](https://github.com/avivsinai/agent-message-queue/issues/948)) ([5c90f57](https://github.com/avivsinai/agent-message-queue/commit/5c90f579058e1576642f40c7d277992cf768b12f))
* **remote:** discover the codex 0.160 symlinked control socket ([#945](https://github.com/avivsinai/agent-message-queue/issues/945)) ([6d5928d](https://github.com/avivsinai/agent-message-queue/commit/6d5928d5ab6f1c7354698a7ce7b0459f8ca12486))
* **remote:** doctor names a stale amq-acp after an upgrade ([#933](https://github.com/avivsinai/agent-message-queue/issues/933)) ([9c5b824](https://github.com/avivsinai/agent-message-queue/commit/9c5b824264a228be632ad61861953f13fef9e631))
* **remote:** refuse a request record held by a case-variant key ([#943](https://github.com/avivsinai/agent-message-queue/issues/943)) ([43845f5](https://github.com/avivsinai/agent-message-queue/commit/43845f560629161e8c6f70fe1d98b53699de6b1d))
* **remote:** Stop hook allows a session bound under bindings/ ([#952](https://github.com/avivsinai/agent-message-queue/issues/952)) ([184b05c](https://github.com/avivsinai/agent-message-queue/commit/184b05c12844e19d66bcc077d345468e34214fd2))
* **remote:** the Buzz DM row names the target, not the request ref ([#946](https://github.com/avivsinai/agent-message-queue/issues/946)) ([c20f00c](https://github.com/avivsinai/agent-message-queue/commit/c20f00c184d8274a35b12b4cbad16c29df9c627d))
* **remote:** the owner sees a failed result write as uncertain ([#941](https://github.com/avivsinai/agent-message-queue/issues/941)) ([eaf3c5f](https://github.com/avivsinai/agent-message-queue/commit/eaf3c5f4adf387029ffd15b239c5851c186cc3e6))

## [0.86.1](https://github.com/avivsinai/agent-message-queue/compare/v0.86.0...v0.86.1) (2026-10-04)


### Bug Fixes

* **remote:** only the owner's Buzz share cancels its request ([#934](https://github.com/avivsinai/agent-message-queue/issues/934)) ([8608a69](https://github.com/avivsinai/agent-message-queue/commit/8608a69998a25388cc50586e3bdb196a34ac2b7d))
* **remote:** the spool drainer replays only a valid local submit ([#935](https://github.com/avivsinai/agent-message-queue/issues/935)) ([917dbfa](https://github.com/avivsinai/agent-message-queue/commit/917dbfadfabd31a4319ab25f157c3aa3dbc4d555))

## [0.86.0](https://github.com/avivsinai/agent-message-queue/compare/v0.85.0...v0.86.0) (2026-10-04)


### Features

* **remote:** block a Claude tool call from the Buzz DM ([#932](https://github.com/avivsinai/agent-message-queue/issues/932)) ([d49be10](https://github.com/avivsinai/agent-message-queue/commit/d49be105cdd0bd5da59b1ec9bbe5b779c139fb92))
* **remote:** pi bridge revision 4 approves a tool call from Buzz ([#926](https://github.com/avivsinai/agent-message-queue/issues/926)) ([517dc3d](https://github.com/avivsinai/agent-message-queue/commit/517dc3df025c879d59b8e8a33715e6bbfea78980))


### Bug Fixes

* **remote:** only the owner's Buzz share may answer an approval ([#930](https://github.com/avivsinai/agent-message-queue/issues/930)) ([f42f46f](https://github.com/avivsinai/agent-message-queue/commit/f42f46fbedef2c7dba58b53126c57ae7c96230d9))

## [0.85.0](https://github.com/avivsinai/agent-message-queue/compare/v0.84.0...v0.85.0) (2026-09-30)


### Features

* **remote:** name the pi build's own remedy when its bridge is too old ([#927](https://github.com/avivsinai/agent-message-queue/issues/927)) ([1c6f855](https://github.com/avivsinai/agent-message-queue/commit/1c6f8551202bdc14120ef7ffcea52f7e20181674))


### Bug Fixes

* **remote:** fence pi bridge revisions and close request-ownership gaps ([#923](https://github.com/avivsinai/agent-message-queue/issues/923)) ([9e83412](https://github.com/avivsinai/agent-message-queue/commit/9e83412d8711de44ec17085f57364b5d09f71b99))

## [0.84.0](https://github.com/avivsinai/agent-message-queue/compare/v0.83.0...v0.84.0) (2026-09-29)


### Features

* **remote:** approve Codex tool calls from the Buzz DM ([#919](https://github.com/avivsinai/agent-message-queue/issues/919)) ([86c4a3c](https://github.com/avivsinai/agent-message-queue/commit/86c4a3c3921240691ddb18080a21835840d8ceb0))


### Bug Fixes

* **remote:** correlate, pin, persist and busy-refuse pi bridge requests ([#920](https://github.com/avivsinai/agent-message-queue/issues/920)) ([a3b5728](https://github.com/avivsinai/agent-message-queue/commit/a3b57287defb8e714cbf6fdec1949bc78c960c7f))

## [0.83.0](https://github.com/avivsinai/agent-message-queue/compare/v0.82.0...v0.83.0) (2026-09-29)


### Features

* **wake:** let an explicit take retire a wake another surface started (--takeover) ([#916](https://github.com/avivsinai/agent-message-queue/issues/916)) ([bd5806c](https://github.com/avivsinai/agent-message-queue/commit/bd5806c849f802d7f395d11cea4a893da9eba68b))

## [0.82.0](https://github.com/avivsinai/agent-message-queue/compare/v0.81.2...v0.82.0) (2026-09-28)


### Features

* **remote:** one owner step enrolls a strict relay share ([#910](https://github.com/avivsinai/agent-message-queue/issues/910)) ([18f6f1c](https://github.com/avivsinai/agent-message-queue/commit/18f6f1cbbd309ca1f2ece2825c6dae8763847583))
* **remote:** ship the pi bridge extension and its public protocol ([#914](https://github.com/avivsinai/agent-message-queue/issues/914)) ([4209f4f](https://github.com/avivsinai/agent-message-queue/commit/4209f4ffd30f5c2153c6b9d4b18aae6b4971efd0))
* **remote:** stream Codex turns live into the Buzz activity view ([#913](https://github.com/avivsinai/agent-message-queue/issues/913)) ([8afa583](https://github.com/avivsinai/agent-message-queue/commit/8afa583d056f567c0b2bf8d87eb95a41d03f7ebc))
* **remote:** support pi as the harness kind; remove kind amit ([#912](https://github.com/avivsinai/agent-message-queue/issues/912)) ([36065c0](https://github.com/avivsinai/agent-message-queue/commit/36065c0472cd99780aa8e360643d3249b3885764))

## [0.81.2](https://github.com/avivsinai/agent-message-queue/compare/v0.81.1...v0.81.2) (2026-09-28)


### Bug Fixes

* **cli:** resolve bridged messages by header ID ([#849](https://github.com/avivsinai/agent-message-queue/issues/849)) ([43e9574](https://github.com/avivsinai/agent-message-queue/commit/43e95743fefd80b79aa8c3704ac9b8c80b62c838))
* **remote:** drop a dead amit pin after /new, reload or fork ([#902](https://github.com/avivsinai/agent-message-queue/issues/902)) ([0c83d8a](https://github.com/avivsinai/agent-message-queue/commit/0c83d8a78ac10deff2a0a39cb91c1b780105a50f))
* **remote:** keep admission evidence when reconcile races submit ([#909](https://github.com/avivsinai/agent-message-queue/issues/909)) ([a197209](https://github.com/avivsinai/agent-message-queue/commit/a197209ecc7d7e3f5343aea04a2f05e1d56487c0))
* **scripts:** stop the keepalive contract probe from leaking its wake ([#906](https://github.com/avivsinai/agent-message-queue/issues/906)) ([4d9665e](https://github.com/avivsinai/agent-message-queue/commit/4d9665ef0fa666ebeed1df0e6c108b27be9f8431))


### Dependencies

* bump github.com/btcsuite/btcd/btcec/v2 from 2.3.4 to 2.5.0 ([#899](https://github.com/avivsinai/agent-message-queue/issues/899)) ([2ef9667](https://github.com/avivsinai/agent-message-queue/commit/2ef96676ece5fb8105f97d21fa08434eb902af82))

## [0.81.1](https://github.com/avivsinai/agent-message-queue/compare/v0.81.0...v0.81.1) (2026-09-27)


### Bug Fixes

* **release:** allow the amq archive to hold fewer binaries on Windows ([#900](https://github.com/avivsinai/agent-message-queue/issues/900)) ([573df18](https://github.com/avivsinai/agent-message-queue/commit/573df1879dc5cc04052bedbfe949a26c377ef92e))
* **release:** re-release a tag's source with the dispatched GoReleaser config ([#903](https://github.com/avivsinai/agent-message-queue/issues/903)) ([c761892](https://github.com/avivsinai/agent-message-queue/commit/c76189212615d9d9165587448ad84da72f083088))
* **remote:** first amit submit after a restart completes ([#901](https://github.com/avivsinai/agent-message-queue/issues/901)) ([baf53e4](https://github.com/avivsinai/agent-message-queue/commit/baf53e47c9271c713912da3dfa4aa10f291641d8))

## [0.81.0](https://github.com/avivsinai/agent-message-queue/compare/v0.80.1...v0.81.0) (2026-09-24)


### Features

* **acp:** install a Buzz harness from the pinned shell ([#877](https://github.com/avivsinai/agent-message-queue/issues/877)) ([5e41e11](https://github.com/avivsinai/agent-message-queue/commit/5e41e11df356fc440bb79de8caf066a5c6fef481))
* **acp:** live ACP v2 cockpit turns over AMQ threads ([#854](https://github.com/avivsinai/agent-message-queue/issues/854)) ([4b929d6](https://github.com/avivsinai/agent-message-queue/commit/4b929d655d2da41ad180ccd3b925a3e501e6bbf2))
* **acp:** remote mode submits Buzz Desktop prompts to one amq-remote target ([#876](https://github.com/avivsinai/agent-message-queue/issues/876)) ([c533d37](https://github.com/avivsinai/agent-message-queue/commit/c533d3741f292f59772cb455f7459dc244447fc8))
* **acp:** steer and cancel live cockpit turns; replies correlate by refs ([#860](https://github.com/avivsinai/agent-message-queue/issues/860)) ([36b92ce](https://github.com/avivsinai/agent-message-queue/commit/36b92ce042259bff2b4aca7698b91c222264854b))
* **acp:** write the AMQ Remote Buzz import in one setup ([#884](https://github.com/avivsinai/agent-message-queue/issues/884)) ([0b80746](https://github.com/avivsinai/agent-message-queue/commit/0b80746e1c61debeca992d8e4a51a3f53461d140))
* **amq-bridge:** trust add provisions peer trust from identity public output (ug3) ([#845](https://github.com/avivsinai/agent-message-queue/issues/845)) ([3785459](https://github.com/avivsinai/agent-message-queue/commit/378545925a1367dae41893fdf4514f22fb2ab3da))
* **remote:** /amq-remote defaults to the AMQ mailbox carrier ([#895](https://github.com/avivsinai/agent-message-queue/issues/895)) ([1a301d0](https://github.com/avivsinai/agent-message-queue/commit/1a301d0d8d14bd85bd25298cbda993360da308a6))
* **remote/claude:** adapter skeleton — registry-backed inspect, honest refusal projection (611.12 PR1) ([#852](https://github.com/avivsinai/agent-message-queue/issues/852)) ([1fe7c8e](https://github.com/avivsinai/agent-message-queue/commit/1fe7c8ea463294b9f20b881f9a6f7a0157b674ec))
* **remote/claude:** submit over the pinned socket wire with a transcript evidence ladder and Stop-hook bridge ([#855](https://github.com/avivsinai/agent-message-queue/issues/855)) ([b86b3c2](https://github.com/avivsinai/agent-message-queue/commit/b86b3c2c91c0a06c9ee4354c499578c41865c145))
* **remote:** attach --self binds the Buzz agent to the invoking session ([#885](https://github.com/avivsinai/agent-message-queue/issues/885)) ([c8d376c](https://github.com/avivsinai/agent-message-queue/commit/c8d376cfb717cbef664dabd198296946de1622fa))
* **remote:** Buzz presence: owned profile, status and policy check (611.17) ([#867](https://github.com/avivsinai/agent-message-queue/issues/867)) ([91dcd05](https://github.com/avivsinai/agent-message-queue/commit/91dcd059285d9a1eba102a55fd813cfe55e1e707))
* **remote:** discover running Claude and Codex sessions for the manifest; serve prints attached targets ([#858](https://github.com/avivsinai/agent-message-queue/issues/858)) ([196ab2c](https://github.com/avivsinai/agent-message-queue/commit/196ab2c8e79ac2016b98ed0dbbd60509313fce1a))
* **remote:** doctor names each failing boundary with a remedy (611.18) ([#869](https://github.com/avivsinai/agent-message-queue/issues/869)) ([954ba7d](https://github.com/avivsinai/agent-message-queue/commit/954ba7df2a6277f9b56315773d2a23f5eae2fdd3))
* **remote:** enroll one bundle and write the relay block ([#878](https://github.com/avivsinai/agent-message-queue/issues/878)) ([92cfb37](https://github.com/avivsinai/agent-message-queue/commit/92cfb37828e5931deebdf26bd87ddcda73ce4226))
* **remote:** NIP-OA body identity — per-kind bodykey enrollment, share command, doctor ([#846](https://github.com/avivsinai/agent-message-queue/issues/846)) ([57a19ad](https://github.com/avivsinai/agent-message-queue/commit/57a19ad295d2c00c74a4c820a0fb688943c7f1fa))
* **remote:** one Buzz agent per session, selected by the ACP model ([#897](https://github.com/avivsinai/agent-message-queue/issues/897)) ([1e3876d](https://github.com/avivsinai/agent-message-queue/commit/1e3876d102da5944e2758a11beac2380bb38b9c7))
* **remote:** owner Buzz DM commands with one editable result row (611.16) ([#866](https://github.com/avivsinai/agent-message-queue/issues/866)) ([85a571f](https://github.com/avivsinai/agent-message-queue/commit/85a571f16084161ab8a1454bd4c6a6494fda9ae2))
* **remote:** project Claude transcript lines into kind 24200 frames ([#868](https://github.com/avivsinai/agent-message-queue/issues/868)) ([a2f5e32](https://github.com/avivsinai/agent-message-queue/commit/a2f5e32055d646961f6e77bcdcc3c687691cb308))
* **remote:** project Codex activity into kind 24200 frames ([#865](https://github.com/avivsinai/agent-message-queue/issues/865)) ([2262535](https://github.com/avivsinai/agent-message-queue/commit/22625356e881ad6a9a76e99c0a8636f831b364de))
* **remote:** relay AUTH for enrolled shares (611.15 slice 1) ([#863](https://github.com/avivsinai/agent-message-queue/issues/863)) ([7a559c9](https://github.com/avivsinai/agent-message-queue/commit/7a559c96cb3daaaadc832daf3d3da5254e1b3389))
* **remote:** serve exports Claude activity for pinned shares (611.17) ([#872](https://github.com/avivsinai/agent-message-queue/issues/872)) ([aa8abe1](https://github.com/avivsinai/agent-message-queue/commit/aa8abe17c5183c97966f2ab1c491288300521023))
* **remote:** serve exports Codex activity for pinned shares (611.17) ([#871](https://github.com/avivsinai/agent-message-queue/issues/871)) ([b14492e](https://github.com/avivsinai/agent-message-queue/commit/b14492e002fcd70f926391d10d47b1d9baba92dc))
* **skills:** /amq-remote connects this session to Buzz in one command ([#887](https://github.com/avivsinai/agent-message-queue/issues/887)) ([761da23](https://github.com/avivsinai/agent-message-queue/commit/761da23d78636df4e7faab83ff10e9e119aed842))


### Bug Fixes

* **acp:** advertise the one destination as the session model ([#883](https://github.com/avivsinai/agent-message-queue/issues/883)) ([5652b9b](https://github.com/avivsinai/agent-message-queue/commit/5652b9bc8a03d97e366b14b6c08f3947255a4e87))
* **acp:** post owner-facing answers into the Buzz DM ([#896](https://github.com/avivsinai/agent-message-queue/issues/896)) ([06b372a](https://github.com/avivsinai/agent-message-queue/commit/06b372a7abfa4b6a9f58925c65a805c354461d13))
* **acp:** queue a busy DM until the session can run it ([#889](https://github.com/avivsinai/agent-message-queue/issues/889)) ([e949eb8](https://github.com/avivsinai/agent-message-queue/commit/e949eb8c5162ef8576bc2ab8839bd0ded0720295))
* **amit:** a foreign-stream refusal on a terminal run lifts once the seam is clean v1 (e3b) ([#839](https://github.com/avivsinai/agent-message-queue/issues/839)) ([761bba4](https://github.com/avivsinai/agent-message-queue/commit/761bba4d11bfea03061c2476956000fe3208128a))
* **amq-remote:** describe only the exits and busy modes v1 has ([#862](https://github.com/avivsinai/agent-message-queue/issues/862)) ([814be90](https://github.com/avivsinai/agent-message-queue/commit/814be903350a9935294ba91e996a7dd4e214d468))
* **amq-remote:** install carrier warn handler + reply router before Reconcile (w4x) ([#836](https://github.com/avivsinai/agent-message-queue/issues/836)) ([fe4f1f2](https://github.com/avivsinai/agent-message-queue/commit/fe4f1f2434b90614bd6a7b5ed6eecca427430d4f))
* **cli:** stop the Codex notify test from spawning a shell ([#873](https://github.com/avivsinai/agent-message-queue/issues/873)) ([0468f74](https://github.com/avivsinai/agent-message-queue/commit/0468f74edbdededb27543835578889ed658c7122))
* **doctor:** name the confirmed relaunch for a wake lock another machine wrote ([#874](https://github.com/avivsinai/agent-message-queue/issues/874)) ([4483165](https://github.com/avivsinai/agent-message-queue/commit/4483165f0253d6669798849bf38b3dfdfe84006f))
* **fsq:** implement Windows directory sync via FlushFileBuffers (u35) ([#847](https://github.com/avivsinai/agent-message-queue/issues/847)) ([644a70f](https://github.com/avivsinai/agent-message-queue/commit/644a70fa802a572b40f0aa0cdb259c224d0f5121))
* **hooks:** keep an existing pre-push hook ([#882](https://github.com/avivsinai/agent-message-queue/issues/882)) ([30f9f75](https://github.com/avivsinai/agent-message-queue/commit/30f9f758363e98f716f68db2acc11333a7ac0bd3))
* **remote/claude:** recover in-flight requests after an endpoint restart; accept meta-flagged deliveries (v2.1.280) ([#859](https://github.com/avivsinai/agent-message-queue/issues/859)) ([b55391f](https://github.com/avivsinai/agent-message-queue/commit/b55391f0b383ef467232beb4d2be138f3a46a021))
* **remote/codex:** synchronize attachment client publication (611.22.20 BK5) ([#842](https://github.com/avivsinai/agent-message-queue/issues/842)) ([920ee64](https://github.com/avivsinai/agent-message-queue/commit/920ee64b6ce5758a6d2db27c276544ce4cd66969))
* **remote:** bound request-store reads to regular files ([#888](https://github.com/avivsinai/agent-message-queue/issues/888)) ([d28a554](https://github.com/avivsinai/agent-message-queue/commit/d28a5544b09b864cc8f8fbe4f2ed742733bc4bf0))
* **remote:** doctor names a missing endpoint route ([#880](https://github.com/avivsinai/agent-message-queue/issues/880)) ([3546be0](https://github.com/avivsinai/agent-message-queue/commit/3546be0dfd247debf0f125532ccc6f3e51c46fa2))
* **remote:** fence store close against in-flight writers ([#886](https://github.com/avivsinai/agent-message-queue/issues/886)) ([f7ba30f](https://github.com/avivsinai/agent-message-queue/commit/f7ba30f2761f0f181a896ea93806095a1b1ae8de))
* **remote:** keep the adapter refusal reason on the snapshot ([#857](https://github.com/avivsinai/agent-message-queue/issues/857)) ([c27d62a](https://github.com/avivsinai/agent-message-queue/commit/c27d62a4baa5933a7b91e1a3b061d8f1551c75d5))
* **remote:** limit the Claude Stop hook to bound sessions ([#894](https://github.com/avivsinai/agent-message-queue/issues/894)) ([6ba3162](https://github.com/avivsinai/agent-message-queue/commit/6ba3162ba3628566fc192ff962c8ce5190d561e7))
* **sender:** serialize Spool transactions across processes with a stable flock (asd) ([#838](https://github.com/avivsinai/agent-message-queue/issues/838)) ([f49593c](https://github.com/avivsinai/agent-message-queue/commit/f49593c7c260990fcd861d3a44ba086f746cda35))
* **tests:** isolate the test home, temp dirs and walks so no test reads or writes the operator's real HOME (988) ([#853](https://github.com/avivsinai/agent-message-queue/issues/853)) ([00f1768](https://github.com/avivsinai/agent-message-queue/commit/00f1768efd681679ef212ff623cbf26bcdea596a))


### Dependencies

* bump golang.org/x/crypto from 0.39.0 to 0.52.0 ([#875](https://github.com/avivsinai/agent-message-queue/issues/875)) ([f627bec](https://github.com/avivsinai/agent-message-queue/commit/f627bec3d3218534b767bf4791e6482ef2949194))

## [0.80.1](https://github.com/avivsinai/agent-message-queue/compare/v0.80.0...v0.80.1) (2026-09-20)


### Bug Fixes

* **amq-remote:** up residue — one refusal shape for one-up-per-root, owner in the refusal, secure existing registry dir (611.13.3) ([#832](https://github.com/avivsinai/agent-message-queue/issues/832)) ([eab8533](https://github.com/avivsinai/agent-message-queue/commit/eab853388169556b09778a21bab2feb82a273b7b))

## [0.80.0](https://github.com/avivsinai/agent-message-queue/compare/v0.79.0...v0.80.0) (2026-09-20)


### Features

* **remote:** .13 up command — lifetime ownership, flag forwarding, wake decoupling, doctor companions (611.13 PR2/3) ([#815](https://github.com/avivsinai/agent-message-queue/issues/815)) ([3245400](https://github.com/avivsinai/agent-message-queue/commit/3245400343cca4b9de30172b1e033eb0b5315878))
* **remote:** amit factory — extension-only adapter over the amq-bridge event log (611.13 PR3/3) ([#816](https://github.com/avivsinai/agent-message-queue/issues/816)) ([93b451a](https://github.com/avivsinai/agent-message-queue/commit/93b451a106251f9ba798a0e827f416fa22d5970c))
* **remote:** manifest + registry + serve + codex/fake/claude factories (611.13 PR1/3) ([#809](https://github.com/avivsinai/agent-message-queue/issues/809)) ([03f3a4c](https://github.com/avivsinai/agent-message-queue/commit/03f3a4cd8c08f59a13db2565b04f4d8fcd6c7a61))


### Bug Fixes

* **amq-remote:** bound up shutdown, stop respawn loops, reclaim phantom companions (611.13.2) ([#817](https://github.com/avivsinai/agent-message-queue/issues/817)) ([e53c701](https://github.com/avivsinai/agent-message-queue/commit/e53c70163ba1f21244fd3a70856f19d519fbbe32))
* **bridge:** transfer-ledger apply state machine + round-4 review fixes (611.14) ([#827](https://github.com/avivsinai/agent-message-queue/issues/827)) ([a97788a](https://github.com/avivsinai/agent-message-queue/commit/a97788a8ff7cdbd4913ff287e4ba72b78ee9c342))
* **cli:** a status message defaults to low priority, as the message-kinds table promises ([#820](https://github.com/avivsinai/agent-message-queue/issues/820)) ([e4f3b87](https://github.com/avivsinai/agent-message-queue/commit/e4f3b87e934bdd07225ab1d2a378fd517e82661e))
* **config:** EnsureAgent round-trips unmodelled config.json keys (611.22.55) ([#821](https://github.com/avivsinai/agent-message-queue/issues/821)) ([26a818b](https://github.com/avivsinai/agent-message-queue/commit/26a818b0fd66afb2ad5dc45d44a3697b7aa735d0))
* **config:** preserve unknown keys in setup and launch ([#823](https://github.com/avivsinai/agent-message-queue/issues/823)) ([357b1a0](https://github.com/avivsinai/agent-message-queue/commit/357b1a009fa150c22dce00f7e1afa67adcf17e57))
* **remote:** serve and doctor audit residue (611.13.4) ([#824](https://github.com/avivsinai/agent-message-queue/issues/824)) ([929f363](https://github.com/avivsinai/agent-message-queue/commit/929f363f933153833a92633fc199127fc6325527))
* **schemas:** remote-session submit evidence enum names only Go's classes (611.22.56) ([#822](https://github.com/avivsinai/agent-message-queue/issues/822)) ([f8b1f0f](https://github.com/avivsinai/agent-message-queue/commit/f8b1f0fe498bc15cf339b41a323daca52138f54d))


### Dependencies

* bump golang.org/x/term from 0.45.0 to 0.46.0 ([#808](https://github.com/avivsinai/agent-message-queue/issues/808)) ([59bc740](https://github.com/avivsinai/agent-message-queue/commit/59bc740fd4eb735e6b501b1e3dbf95499a6ecf43))

## [0.79.0](https://github.com/avivsinai/agent-message-queue/compare/v0.78.9...v0.79.0) (2026-09-18)


### Features

* **remote:** durable outgoing sender spool + .7 CLI integration ([#802](https://github.com/avivsinai/agent-message-queue/issues/802)) ([cc13d31](https://github.com/avivsinai/agent-message-queue/commit/cc13d3151ee5dffa2012d884ae1fbf054702d91c))
* **remote:** optional MinEvidence submit-input floor (Wave A.4) ([#803](https://github.com/avivsinai/agent-message-queue/issues/803)) ([38f8fda](https://github.com/avivsinai/agent-message-queue/commit/38f8fdaefc5d1f7035feef0f34fba7b2600c8db5))
* **remote:** print achieved evidence class on submit ([#803](https://github.com/avivsinai/agent-message-queue/issues/803) follow-up) ([#807](https://github.com/avivsinai/agent-message-queue/issues/807)) ([2ae43c9](https://github.com/avivsinai/agent-message-queue/commit/2ae43c99f236668e176d78817c4b936ee537e381))
* **remote:** register mailbox handle in config.json on serve startup (.10) ([#804](https://github.com/avivsinai/agent-message-queue/issues/804)) ([fe17f43](https://github.com/avivsinai/agent-message-queue/commit/fe17f439f1f9f5b5275d13906b1ab7cec527c88b))


### Bug Fixes

* **core:** per-key drain obligations + marker-only retry retirement (611.22.48) ([#806](https://github.com/avivsinai/agent-message-queue/issues/806)) ([ecf4c78](https://github.com/avivsinai/agent-message-queue/commit/ecf4c782153d50240ffc9c704fe4e38d11e2e68b))
* **remote:** bounded retention + aggregate quota (BK4 611.22.19) ([#800](https://github.com/avivsinai/agent-message-queue/issues/800)) ([83108cd](https://github.com/avivsinai/agent-message-queue/commit/83108cdc24d044f36707dc829c1b8c6fb68c4c56))

## [0.78.9](https://github.com/avivsinai/agent-message-queue/compare/v0.78.8...v0.78.9) (2026-09-16)


### Bug Fixes

* **611.23:** pre-bind sun_path length check with typed error ([#792](https://github.com/avivsinai/agent-message-queue/issues/792)) ([c20cac3](https://github.com/avivsinai/agent-message-queue/commit/c20cac399b20fd3f3b92883afe042875e7f605c8))
* **7ra:** scrub parent environment before spawning wake child process ([#790](https://github.com/avivsinai/agent-message-queue/issues/790)) ([92efbb3](https://github.com/avivsinai/agent-message-queue/commit/92efbb39f78a0dfb38843a5da93a6cdac97f88ce))
* **fdf:** widen inject timeout from 1s to 5s in wall-clock-sensitive wake tests ([#794](https://github.com/avivsinai/agent-message-queue/issues/794)) ([2095868](https://github.com/avivsinai/agent-message-queue/commit/20958682e8c4977cae71af70a46876dc0d5e7aca))
* **pgn:** guide user to recovery when wake cleanup hits changed-stage refusal ([#797](https://github.com/avivsinai/agent-message-queue/issues/797)) ([0351e24](https://github.com/avivsinai/agent-message-queue/commit/0351e24c1a3efd564b50965f87229f7b007649ca))
* **t64:** persist degraded notifier status on attention-only fallback ([#796](https://github.com/avivsinai/agent-message-queue/issues/796)) ([c65d3df](https://github.com/avivsinai/agent-message-queue/commit/c65d3df8e395bd9d9ee51fd9738494e828c90489))

## [0.78.8](https://github.com/avivsinai/agent-message-queue/compare/v0.78.7...v0.78.8) (2026-09-16)


### Bug Fixes

* **65s:** bind Darwin control listener under lifecycle guard + revalidate ([#787](https://github.com/avivsinai/agent-message-queue/issues/787)) ([a6e0c25](https://github.com/avivsinai/agent-message-queue/commit/a6e0c25e53b488818e05483a1c62700d84fda30f))
* **byc:** revalidate canonical wake namespace before authoritative reads + blind-unlinks ([#788](https://github.com/avivsinai/agent-message-queue/issues/788)) ([57eeb40](https://github.com/avivsinai/agent-message-queue/commit/57eeb401c9cd7855dd4335278626668f2d213dfc))

## [0.78.7](https://github.com/avivsinai/agent-message-queue/compare/v0.78.6...v0.78.7) (2026-09-16)


### Bug Fixes

* **amqio:** curtail full cur resweep on persistent read failures (611.22.46) ([#783](https://github.com/avivsinai/agent-message-queue/issues/783)) ([92b711c](https://github.com/avivsinai/agent-message-queue/commit/92b711cda8edadf919188bcec16d1628f24679d8))
* **core:** gate Reconcile/Tick on lifecycle state (611.22.47) ([#782](https://github.com/avivsinai/agent-message-queue/issues/782)) ([86ee4b9](https://github.com/avivsinai/agent-message-queue/commit/86ee4b99f17e61f4a8d439c2e3315556310b0fcb))
* **core:** move carrier.Publish outside e.mu (611.22.48) ([#784](https://github.com/avivsinai/agent-message-queue/issues/784)) ([2a5e583](https://github.com/avivsinai/agent-message-queue/commit/2a5e58363df20b87925e9765d5be8dee94236703))

## [0.78.6](https://github.com/avivsinai/agent-message-queue/compare/v0.78.5...v0.78.6) (2026-09-16)


### Bug Fixes

* **cli:** classify non-ENOENT session Lstat as ErrPeerRootUnreachable (611.22.42) ([#780](https://github.com/avivsinai/agent-message-queue/issues/780)) ([8766aee](https://github.com/avivsinai/agent-message-queue/commit/8766aeefcaf19a57219228847dac67f6c24edc0d))

## [0.78.5](https://github.com/avivsinai/agent-message-queue/compare/v0.78.4...v0.78.5) (2026-09-16)


### Bug Fixes

* **amqio:** gate cross-session reply on ValidateExistingMailboxLayout (611.22.43) ([#777](https://github.com/avivsinai/agent-message-queue/issues/777)) ([db7c7dd](https://github.com/avivsinai/agent-message-queue/commit/db7c7dd244e8775cfc50bad5224da779c6959092))
* **amqio:** validate reply-ledger id in read+write (bead 611.22.44) ([#778](https://github.com/avivsinai/agent-message-queue/issues/778)) ([bc49e24](https://github.com/avivsinai/agent-message-queue/commit/bc49e24efa8b66897cca47123c22f677d288554f))

## [0.78.4](https://github.com/avivsinai/agent-message-queue/compare/v0.78.3...v0.78.4) (2026-09-16)


### Bug Fixes

* **remote/core:** compare history evidence against the record's stable digest, not the full memo ([#774](https://github.com/avivsinai/agent-message-queue/issues/774)) ([5757bf2](https://github.com/avivsinai/agent-message-queue/commit/5757bf2c7bb54f24ff479845b50e6c5dcc2407e4))

## [0.78.3](https://github.com/avivsinai/agent-message-queue/compare/v0.78.2...v0.78.3) (2026-09-15)


### Bug Fixes

* **remote/codex:** check terminal before the lostStateGen guard in the turn/start continuation (e5q) ([#769](https://github.com/avivsinai/agent-message-queue/issues/769)) ([1a4c831](https://github.com/avivsinai/agent-message-queue/commit/1a4c831380c5d83c88a67be83cf5ddad87f995e8))
* **remote/codex:** testDispatchGate becomes atomic.Pointer with a single write path (jb7) ([#770](https://github.com/avivsinai/agent-message-queue/issues/770)) ([37d2a08](https://github.com/avivsinai/agent-message-queue/commit/37d2a086d1c7bc6a7fcfbdd7b5f4eacbd84d156d))

## [0.78.2](https://github.com/avivsinai/agent-message-queue/compare/v0.78.1...v0.78.2) (2026-09-15)


### Bug Fixes

* **cli:** register amit as a coop-named argv harness ([#762](https://github.com/avivsinai/agent-message-queue/issues/762)) ([491e02a](https://github.com/avivsinai/agent-message-queue/commit/491e02a0417e804414745b37f9ee4f671312f108))
* **remote/codex:** lost-state generation guard on the turn/start restoration path (611.22.39-r2) ([#764](https://github.com/avivsinai/agent-message-queue/issues/764)) ([661a9fb](https://github.com/avivsinai/agent-message-queue/commit/661a9fbcc156a833c959f35345beee79f7547518))
* **remote/core:** durable ack-confirmed flag so ack replay converges across restarts (611.22.34) ([#767](https://github.com/avivsinai/agent-message-queue/issues/767)) ([879914e](https://github.com/avivsinai/agent-message-queue/commit/879914ee942e881b886c76d81b6af92e64d4468e))
* **remote/requests:** CompactOne marks the tombstone published so Reconcile does not republish it (611.22.41) ([#766](https://github.com/avivsinai/agent-message-queue/issues/766)) ([054dd62](https://github.com/avivsinai/agent-message-queue/commit/054dd62b4670dcc5635e50bc4d2dc0d049b6e677))

## [0.78.1](https://github.com/avivsinai/agent-message-queue/compare/v0.78.0...v0.78.1) (2026-09-15)


### Bug Fixes

* **codex/ws:** bound the close-frame reply and Client.Respond write (611.22.40) ([#759](https://github.com/avivsinai/agent-message-queue/issues/759)) ([f0e98ad](https://github.com/avivsinai/agent-message-queue/commit/f0e98ad702a360d5e8670a7224c3f578c3c4f0ed))
* **codex:** drop stale activeTurn on notLoaded/systemError status (611.22.39) ([#758](https://github.com/avivsinai/agent-message-queue/issues/758)) ([7e8e0e4](https://github.com/avivsinai/agent-message-queue/commit/7e8e0e44b726615abd6c20b00bcd46268757ab26))
* **codex:** Inspect picks PendingInteraction deterministically — oldest first (yl0) ([#760](https://github.com/avivsinai/agent-message-queue/issues/760)) ([144a76d](https://github.com/avivsinai/agent-message-queue/commit/144a76ddd5b83160b13b9bc4cc63ca13f943b8a9))
* **fsq:** sync every mailbox level a first-contact delivery creates ([#742](https://github.com/avivsinai/agent-message-queue/issues/742)) ([2087569](https://github.com/avivsinai/agent-message-queue/commit/2087569e982cbd95507e34c3956d3c8af6027ec9))
* **remote/amqio:** a visible-but-unsynced publish is not a durable publish ([#754](https://github.com/avivsinai/agent-message-queue/issues/754)) ([9d968cd](https://github.com/avivsinai/agent-message-queue/commit/9d968cdfdef5f33f17343bfe1edb20446181f0da))
* **remote/amqio:** answer a cross-project caller in ITS root, not ours ([#743](https://github.com/avivsinai/agent-message-queue/issues/743)) ([5befa1e](https://github.com/avivsinai/agent-message-queue/commit/5befa1eb47651a3d8f1008310a251b8b29645884))
* **remote/amqio:** make the creator host injective ([#747](https://github.com/avivsinai/agent-message-queue/issues/747)) ([a6641e0](https://github.com/avivsinai/agent-message-queue/commit/a6641e081a64369350c016ca9863718bf484b576))
* **remote/amqio:** reconcile claimed-but-unreceipted commands in cur ([#752](https://github.com/avivsinai/agent-message-queue/issues/752)) ([2ab67bb](https://github.com/avivsinai/agent-message-queue/commit/2ab67bb87efff2a90543b56e9265bf542420df45))
* **remote/codex:** install handlers before the read pump starts ([#751](https://github.com/avivsinai/agent-message-queue/issues/751)) ([eb0efa9](https://github.com/avivsinai/agent-message-queue/commit/eb0efa93eb606f61efa98ab5146cda2f216f84de))
* **remote/codex:** release acked evidence; never treat absence as refusal ([#744](https://github.com/avivsinai/agent-message-queue/issues/744)) ([d6c19be](https://github.com/avivsinai/agent-message-queue/commit/d6c19be7b45b527cc868460aeac1cae3a74664d3))
* **remote/core:** B14e — bounded compaction with per-record re-read + settlement gate ([#753](https://github.com/avivsinai/agent-message-queue/issues/753)) ([d57b0e0](https://github.com/avivsinai/agent-message-queue/commit/d57b0e04ba53762fcc599e06fdf5d0733e96e34d))
* **remote/core:** endpoint lifecycle accepting/draining/closed; D1 gate at admitDeferred ([#755](https://github.com/avivsinai/agent-message-queue/issues/755)) ([5b7f200](https://github.com/avivsinai/agent-message-queue/commit/5b7f20037b4ee06411a4e1f4ccbd6e2e18710b60))
* **remote/core:** per-runtime reservation fail-closed + raced-cancel confirmation (B14c) ([#739](https://github.com/avivsinai/agent-message-queue/issues/739)) ([250c642](https://github.com/avivsinai/agent-message-queue/commit/250c642b1ca6a6753d89b914fb673d7dfaad4a4b))
* **remote/ipc:** bound every I/O boundary; a ctx error is not a failure ([#746](https://github.com/avivsinai/agent-message-queue/issues/746)) ([3961080](https://github.com/avivsinai/agent-message-queue/commit/39610809d2155f6b9fdd7f09115d75b08771410e))
* **remote/protocol:** the digest doc contradicted the digest ([#748](https://github.com/avivsinai/agent-message-queue/issues/748)) ([85d124a](https://github.com/avivsinai/agent-message-queue/commit/85d124af3fd6ea2780d92049f2c63a32ff87794a))


### Dependencies

* bump golang.org/x/sys from 0.47.0 to 0.48.0 ([#740](https://github.com/avivsinai/agent-message-queue/issues/740)) ([418d3a7](https://github.com/avivsinai/agent-message-queue/commit/418d3a759faf24ac14f1427b948d260320f89646))

## [0.78.0](https://github.com/avivsinai/agent-message-queue/compare/v0.77.3...v0.78.0) (2026-09-12)


### Features

* **remote:** request core, endpoint, fake runtime, AMQ carrier and amq-remote CLI ([f7a1a46](https://github.com/avivsinai/agent-message-queue/commit/f7a1a462f0a8b17253a273611c2935e0de091a9f))


### Bug Fixes

* **remote/amqio:** a store refusal is not a durable answer ([#745](https://github.com/avivsinai/agent-message-queue/issues/745)) ([2097dcf](https://github.com/avivsinai/agent-message-queue/commit/2097dcf765bef867587b00d683c3a8e502e8b597))
* **remote/codex:** bound writer + non-lossy reply-required + safe teardown (B14b) ([f530140](https://github.com/avivsinai/agent-message-queue/commit/f530140a30d7f99ff6372d2c0b60c62ac6b01f5f))
* **remote:** disable busy=queue and deliver=steer in v1 (B05/D1) ([da9d568](https://github.com/avivsinai/agent-message-queue/commit/da9d568f04c834ebfbe4a37a6e84cb03c3c88747))
* **remote:** interaction respond validates before persisting, refusal clears intent (B07) ([fec0b51](https://github.com/avivsinai/agent-message-queue/commit/fec0b51646a0743c90fa18e05c33f0f268ac9e2d))
* **remote:** native acks outside e.mu + explicit unlock discipline (B14a) ([f1156a9](https://github.com/avivsinai/agent-message-queue/commit/f1156a9ed658469a006ea8c750d8e7ba506008dc))
* **remote:** reconcile replays native ack of unacked terminal evidence (B06) ([049c18b](https://github.com/avivsinai/agent-message-queue/commit/049c18bd9df0afa1da1c0bb1e7dcaf99272d6c0d))

## [0.77.3](https://github.com/avivsinai/agent-message-queue/compare/v0.77.2...v0.77.3) (2026-09-05)


### Bug Fixes

* **cli:** tell agents a live wake makes watch and monitor redundant ([#718](https://github.com/avivsinai/agent-message-queue/issues/718)) ([2de1bae](https://github.com/avivsinai/agent-message-queue/commit/2de1baeaa4310c38483cf5cc089207ec4bacb173))
* **skills:** support Grok Bot local AMQ and wake-first waits ([#722](https://github.com/avivsinai/agent-message-queue/issues/722)) ([5b7ee45](https://github.com/avivsinai/agent-message-queue/commit/5b7ee45b6ee62ce6c7c7ba8e99220d7c20182bf8))

## [0.77.2](https://github.com/avivsinai/agent-message-queue/compare/v0.77.1...v0.77.2) (2026-09-05)


### Bug Fixes

* **coop:** recover stale reboot state and bind Codex naming to process ([#719](https://github.com/avivsinai/agent-message-queue/issues/719)) ([f247e37](https://github.com/avivsinai/agent-message-queue/commit/f247e3752c2cd5f9a1c9b5fa00976a765c242f2f))

## [0.77.1](https://github.com/avivsinai/agent-message-queue/compare/v0.77.0...v0.77.1) (2026-09-03)


### Bug Fixes

* **test:** isolate the test cwd from live queues and stop ledger appends recreating mailboxes ([#712](https://github.com/avivsinai/agent-message-queue/issues/712)) ([324ceb5](https://github.com/avivsinai/agent-message-queue/commit/324ceb52b4e422b56a901a08ace15f27aacf101c))
* **trace:** preserve contradictory ledger history through compaction ([#713](https://github.com/avivsinai/agent-message-queue/issues/713)) ([d4abe78](https://github.com/avivsinai/agent-message-queue/commit/d4abe78e3f2689b8a7171fb760069926732316c3))
* **wake:** re-arm deferred cohorts and type rotation-only ledger errors ([#710](https://github.com/avivsinai/agent-message-queue/issues/710)) ([a2b30f3](https://github.com/avivsinai/agent-message-queue/commit/a2b30f3a87348e5ee4aba88572b4347d2eadec5e))
* **wake:** retire a wake whose lock vanished during its graceful exit ([#715](https://github.com/avivsinai/agent-message-queue/issues/715)) ([92afe29](https://github.com/avivsinai/agent-message-queue/commit/92afe2997fb569cfdea14a05978536cc6a0fb925))

## [0.77.0](https://github.com/avivsinai/agent-message-queue/compare/v0.76.0...v0.77.0) (2026-09-02)


### Features

* **wake:** add durable notification-attempt ledger ([#700](https://github.com/avivsinai/agent-message-queue/issues/700)) ([3601cb6](https://github.com/avivsinai/agent-message-queue/commit/3601cb6881ca49c388ef41008f75634eb295e7f0))
* **wake:** add inject-via provider acceptance protocol ([#704](https://github.com/avivsinai/agent-message-queue/issues/704)) ([7d7490b](https://github.com/avivsinai/agent-message-queue/commit/7d7490b71648e82f56a75f7006c87550c89390eb))


### Bug Fixes

* **trace:** distinguish absent ledger from missing record ([#705](https://github.com/avivsinai/agent-message-queue/issues/705)) ([7a27195](https://github.com/avivsinai/agent-message-queue/commit/7a2719522cf927fb3b22106dcb5a788512cf0c8d))
* **wake:** bind the inbox parent directory identity through repair ([#698](https://github.com/avivsinai/agent-message-queue/issues/698)) ([7f96d4c](https://github.com/avivsinai/agent-message-queue/commit/7f96d4ce438ed40299d1ecd763451738845eed72))
* **wake:** close release-gate injector and ledger findings ([#706](https://github.com/avivsinai/agent-message-queue/issues/706)) ([c8837fb](https://github.com/avivsinai/agent-message-queue/commit/c8837fbc998b64216707a5e8cb525f56d4889a80))
* **wake:** protect a published successor during cleanup and stop ([#695](https://github.com/avivsinai/agent-message-queue/issues/695)) ([8605c49](https://github.com/avivsinai/agent-message-queue/commit/8605c49ed318072760afb209d98034858e307842))
* **wake:** record deferred interrupts and restore ledger write-failure evidence ([#709](https://github.com/avivsinai/agent-message-queue/issues/709)) ([2674059](https://github.com/avivsinai/agent-message-queue/commit/2674059388b0f285229b33e3ffcf4168ec3f95cf))

## [0.76.0](https://github.com/avivsinai/agent-message-queue/compare/v0.75.0...v0.76.0) (2026-08-31)


### Features

* **keepalive:** support native Windows agent adapters ([#697](https://github.com/avivsinai/agent-message-queue/issues/697)) ([51eabc9](https://github.com/avivsinai/agent-message-queue/commit/51eabc9600fe89d85546f823fadd8bb0fff2cff8))

## [0.75.0](https://github.com/avivsinai/agent-message-queue/compare/v0.74.1...v0.75.0) (2026-08-30)


### Features

* **bridge:** envelope v2 length-prefix and payload_b64 ([fe3ea1e](https://github.com/avivsinai/agent-message-queue/commit/fe3ea1e265794678d396ef2a296934b1037ddd92))


### Bug Fixes

* **bridge:** derive hop-probe ids and allow slash in thread_id ([fe3ea1e](https://github.com/avivsinai/agent-message-queue/commit/fe3ea1e265794678d396ef2a296934b1037ddd92))

## [0.74.1](https://github.com/avivsinai/agent-message-queue/compare/v0.74.0...v0.74.1) (2026-08-29)


### Bug Fixes

* **doctor:** find the codex skill where npx skills add installs it ([#688](https://github.com/avivsinai/agent-message-queue/issues/688)) ([7d10de5](https://github.com/avivsinai/agent-message-queue/commit/7d10de5c910dfe84a1e2a5169358b60b75209e7c))
* **launch:** retry tmux new-session once after server exit race ([#692](https://github.com/avivsinai/agent-message-queue/issues/692)) ([a51d19f](https://github.com/avivsinai/agent-message-queue/commit/a51d19ff62892fb135267c6e775a41d9bbf377eb))
* **wake:** self-upgrade after the running image path is unlinked ([#691](https://github.com/avivsinai/agent-message-queue/issues/691)) ([9314771](https://github.com/avivsinai/agent-message-queue/commit/9314771d07b46c94a467bd0c82a1379fde4de188))

## [0.74.0](https://github.com/avivsinai/agent-message-queue/compare/v0.73.0...v0.74.0) (2026-08-28)


### Features

* **keepalive:** re-exec a strictly newer supervisor image in place ([#672](https://github.com/avivsinai/agent-message-queue/issues/672)) ([dc15276](https://github.com/avivsinai/agent-message-queue/commit/dc15276d62bdb9077c82639c511a44817a7f1b7e))
* **selfupgrade:** crash-loop guard and darwin stage identity checks ([#677](https://github.com/avivsinai/agent-message-queue/issues/677)) ([3e7deca](https://github.com/avivsinai/agent-message-queue/commit/3e7deca27ca52df883a4382897662476c3981bd1))
* **upgrade:** package-manager-aware amq upgrade with companion --all ([#674](https://github.com/avivsinai/agent-message-queue/issues/674)) ([7eaec7f](https://github.com/avivsinai/agent-message-queue/commit/7eaec7f4e4d1b58fcf84c6f60c29f09fa9903869))


### Bug Fixes

* **bridge:** prefer GNU stat for enqueue config mode ([#686](https://github.com/avivsinai/agent-message-queue/issues/686)) ([71a2379](https://github.com/avivsinai/agent-message-queue/commit/71a2379719a4b91c345cb6a326a8232b4d766f9a))
* **cli:** assert physical canonical roots in env test ([#678](https://github.com/avivsinai/agent-message-queue/issues/678)) ([ecccfee](https://github.com/avivsinai/agent-message-queue/commit/ecccfee71f208381ac7fc49540e6db5883b44add))
* **cli:** isolate nested worktree root discovery ([#676](https://github.com/avivsinai/agent-message-queue/issues/676)) ([c7e73ae](https://github.com/avivsinai/agent-message-queue/commit/c7e73aed9239f81895f366a401bd0d6108332cab))
* **selfupgrade:** read candidate versions from build info ([#675](https://github.com/avivsinai/agent-message-queue/issues/675)) ([79cb14c](https://github.com/avivsinai/agent-message-queue/commit/79cb14c759df7262b199050149e4f4880d374cba))
* **update:** reject unpublished sentinel latest versions ([#685](https://github.com/avivsinai/agent-message-queue/issues/685)) ([cf0ada9](https://github.com/avivsinai/agent-message-queue/commit/cf0ada91809a54b101f7b36f19e37b4fec73b74a))
* **wake:** retry restart readiness when the record changes while opening ([#683](https://github.com/avivsinai/agent-message-queue/issues/683)) ([fc85bea](https://github.com/avivsinai/agent-message-queue/commit/fc85beaf9783510235d559769cb486074727810e))

## [0.73.0](https://github.com/avivsinai/agent-message-queue/compare/v0.72.0...v0.73.0) (2026-08-27)


### Features

* **launch:** name managed Claude sessions from the plan ([#668](https://github.com/avivsinai/agent-message-queue/issues/668)) ([c83e997](https://github.com/avivsinai/agent-message-queue/commit/c83e997e54add35ac6c666db08a5526fa0ce0193))


### Bug Fixes

* **coop:** unify the harness naming table with the launch provider set ([#666](https://github.com/avivsinai/agent-message-queue/issues/666)) ([a76c0e9](https://github.com/avivsinai/agent-message-queue/commit/a76c0e9aabd798867ea496ec09d463ccf08f6320))

## [0.72.0](https://github.com/avivsinai/agent-message-queue/compare/v0.71.0...v0.72.0) (2026-08-26)


### Features

* **coop:** name harness sessions &lt;session&gt;/&lt;handle&gt; by default ([#664](https://github.com/avivsinai/agent-message-queue/issues/664)) ([b809591](https://github.com/avivsinai/agent-message-queue/commit/b8095914b3e2603e1a79a47986657c40c2884cef))
* **launch:** honor project-root authority and adopt squad argv grammar ([#663](https://github.com/avivsinai/agent-message-queue/issues/663)) ([7421b8e](https://github.com/avivsinai/agent-message-queue/commit/7421b8ec77eeeed99746450786315a1e83f2cc0e))


### Bug Fixes

* **coop:** refuse --named under a managed launch ([#659](https://github.com/avivsinai/agent-message-queue/issues/659)) ([4280e7f](https://github.com/avivsinai/agent-message-queue/commit/4280e7f2d3932a1dafa028e93d89c207e9ccadda))
* **launch:** classify an exited tmux server as a missing target ([#665](https://github.com/avivsinai/agent-message-queue/issues/665)) ([8e24caa](https://github.com/avivsinai/agent-message-queue/commit/8e24caa59f78ae154f265952290b71849c36e6b1))
* **wake:** tolerate ctime-only staging races and supersede refused restart records ([#654](https://github.com/avivsinai/agent-message-queue/issues/654)) ([e7b5144](https://github.com/avivsinai/agent-message-queue/commit/e7b5144fc613abe2bb06acbd5fb5e4fb2642d713))

## [0.71.0](https://github.com/avivsinai/agent-message-queue/compare/v0.70.0...v0.71.0) (2026-08-26)


### Features

* **keepalive:** add claude-print submitted seat for existing Claude sessions ([#653](https://github.com/avivsinai/agent-message-queue/issues/653)) ([b1c7455](https://github.com/avivsinai/agent-message-queue/commit/b1c745560e1cc64ecc011b2f3692161e99936061))
* **keepalive:** add codex-queue submitted seat for live Codex threads ([#651](https://github.com/avivsinai/agent-message-queue/issues/651)) ([7a7fbc6](https://github.com/avivsinai/agent-message-queue/commit/7a7fbc6ce9b7218b59dffa117c27590e2f13569b))


### Bug Fixes

* **coop:** detect named inject TTY via /dev/tty ([#649](https://github.com/avivsinai/agent-message-queue/issues/649)) ([a32c500](https://github.com/avivsinai/agent-message-queue/commit/a32c5006b9c528912babc124c3d496cc0515f69c))
* **keepalive:** isolate hookinstall tests from HOME and self-heal stale hooks ([#652](https://github.com/avivsinai/agent-message-queue/issues/652)) ([5340ad0](https://github.com/avivsinai/agent-message-queue/commit/5340ad018a20c1d390c8276c061d33b06726657b))

## [0.70.0](https://github.com/avivsinai/agent-message-queue/compare/v0.69.0...v0.70.0) (2026-08-25)


### Features

* **wake:** add gated GUI app seat scaffolds ([#644](https://github.com/avivsinai/agent-message-queue/issues/644)) ([30d0180](https://github.com/avivsinai/agent-message-queue/commit/30d018035656902810ddb9c1897ee3ef23e4022b))
* **wake:** ship gated GUI deep-link prefill seats ([#647](https://github.com/avivsinai/agent-message-queue/issues/647)) ([108211c](https://github.com/avivsinai/agent-message-queue/commit/108211ce2dcc72207711f53fcfe1373bf17d4616))

## [0.69.0](https://github.com/avivsinai/agent-message-queue/compare/v0.68.0...v0.69.0) (2026-08-24)


### Features

* **coop:** add opt-in --named flag for CLI session naming ([#642](https://github.com/avivsinai/agent-message-queue/issues/642)) ([d860af6](https://github.com/avivsinai/agent-message-queue/commit/d860af6bc5a894bea915388f82cdf29ab7d93e8d))

## [0.68.0](https://github.com/avivsinai/agent-message-queue/compare/v0.67.2...v0.68.0) (2026-08-22)


### Features

* **acp:** add Buzz remote-task safety to amq-acp ([#637](https://github.com/avivsinai/agent-message-queue/issues/637)) ([cb8b011](https://github.com/avivsinai/agent-message-queue/commit/cb8b0113bc1ab37aaf5a0c7e8c57370d6228aa27))

## [0.67.2](https://github.com/avivsinai/agent-message-queue/compare/v0.67.1...v0.67.2) (2026-08-22)


### Bug Fixes

* **wake:** self-upgrade after Homebrew Cellar unlink ([#634](https://github.com/avivsinai/agent-message-queue/issues/634)) ([8094f26](https://github.com/avivsinai/agent-message-queue/commit/8094f26cd35241e58e0a8e3fe79c41428c8ee6f7))

## [0.67.1](https://github.com/avivsinai/agent-message-queue/compare/v0.67.0...v0.67.1) (2026-08-22)


### Bug Fixes

* **acp:** accept v1 baseline resource_link in session/prompt ([#631](https://github.com/avivsinai/agent-message-queue/issues/631)) ([2d78fb6](https://github.com/avivsinai/agent-message-queue/commit/2d78fb667986cef6a09c640a9fc8c8c7e201d968))

## [0.67.0](https://github.com/avivsinai/agent-message-queue/compare/v0.66.1...v0.67.0) (2026-08-22)


### Features

* **acp:** publish amq-acp asset and Buzz BYOH harness ([#629](https://github.com/avivsinai/agent-message-queue/issues/629)) ([4ffbaed](https://github.com/avivsinai/agent-message-queue/commit/4ffbaed70714f9e3c53350cd3294a2090d0915a3))

## [0.66.1](https://github.com/avivsinai/agent-message-queue/compare/v0.66.0...v0.66.1) (2026-08-21)


### Bug Fixes

* **bridge:** keep opaque thread id on Bot hop replies ([#626](https://github.com/avivsinai/agent-message-queue/issues/626)) ([81e8266](https://github.com/avivsinai/agent-message-queue/commit/81e82663556673359d3de7ef64acab41b21d3bd4))

## [0.66.0](https://github.com/avivsinai/agent-message-queue/compare/v0.65.3...v0.66.0) (2026-08-21)


### Features

* **acp:** add truthful ACP v1 stdio companion ([adbf598](https://github.com/avivsinai/agent-message-queue/commit/adbf5985709e431ce6ed0804608e3854ed8b468c))
* **bridge:** add amq-bridge companion courier with Ed25519 host auth ([adbf598](https://github.com/avivsinai/agent-message-queue/commit/adbf5985709e431ce6ed0804608e3854ed8b468c))
* **bridge:** apply Bot-dropped envelopes into local Maildir ([#624](https://github.com/avivsinai/agent-message-queue/issues/624)) ([a1a2767](https://github.com/avivsinai/agent-message-queue/commit/a1a2767d08abfea368f7d526fd5d818419efd906))
* **cli:** treat Grok Build as a first-class skill peer ([#623](https://github.com/avivsinai/agent-message-queue/issues/623)) ([d3707ba](https://github.com/avivsinai/agent-message-queue/commit/d3707baa458f068fc8e93b15d5b6b17e3ec6ed12))

## [0.65.3](https://github.com/avivsinai/agent-message-queue/compare/v0.65.2...v0.65.3) (2026-08-19)


### Bug Fixes

* **cli:** bootstrap absent coop roots fail-closed with exclusive nofollow creation ([#613](https://github.com/avivsinai/agent-message-queue/issues/613)) ([6b98e87](https://github.com/avivsinai/agent-message-queue/commit/6b98e877fa97c832d95bd2b11de5132262e65138))
* **fsq:** make windows publication and dlq moves no-replace ([#614](https://github.com/avivsinai/agent-message-queue/issues/614)) ([d0516d6](https://github.com/avivsinai/agent-message-queue/commit/d0516d618385ea2e18225e3335bfd207bde4539c))
* **fsq:** no-replace publication and claim on unix with unique tmp attempts and DLQ byte-compare recovery ([#604](https://github.com/avivsinai/agent-message-queue/issues/604)) ([872f395](https://github.com/avivsinai/agent-message-queue/commit/872f395dcc2e79fcc8429860cbd6ab8bd189bf0c))
* **fsq:** validate mailbox entrypoints, keep destinations on rename failure, fail closed on DLQ id RNG error ([#588](https://github.com/avivsinai/agent-message-queue/issues/588)) ([a168ba2](https://github.com/avivsinai/agent-message-queue/commit/a168ba2eb69da20440295854662d698af8db327f))
* **keepalive:** fail closed on cmux liveness and persist tty ownership across supervisor restarts ([#594](https://github.com/avivsinai/agent-message-queue/issues/594)) ([e228470](https://github.com/avivsinai/agent-message-queue/commit/e2284709ce6237ee18ca49288decb59ad90fe58e))
* **keepalive:** fail closed on hook config rewrites and launchd plist identity ([#609](https://github.com/avivsinai/agent-message-queue/issues/609)) ([0ba702e](https://github.com/avivsinai/agent-message-queue/commit/0ba702e54f610e0a8052762550821f7c82d3f4fe))
* **keepalive:** give the gc serialization test fixture a 0700 registry dir ([#615](https://github.com/avivsinai/agent-message-queue/issues/615)) ([f44fef8](https://github.com/avivsinai/agent-message-queue/commit/f44fef8fce1b8ad5a6d5e84fc90af5df800a4d71))
* **keepalive:** harden registry identity, locks, and canonicalization ([#611](https://github.com/avivsinai/agent-message-queue/issues/611)) ([f275472](https://github.com/avivsinai/agent-message-queue/commit/f2754722bca5dadce47b1b904a39914767a81ee9))
* **keepalive:** open file adapter targets nofollow/nonblock and refuse non-regular files ([#590](https://github.com/avivsinai/agent-message-queue/issues/590)) ([f464b3a](https://github.com/avivsinai/agent-message-queue/commit/f464b3aa126309239d02a0362e28edf54c291241))
* **keepalive:** run gc under the registration lock and parse ready markers strictly ([#612](https://github.com/avivsinai/agent-message-queue/issues/612)) ([da3aeee](https://github.com/avivsinai/agent-message-queue/commit/da3aeee311dbec42850321117c55e9ba597d2ef4))
* **keepalive:** use a private exclusive timeout marker and process-group termination in the session hook ([#589](https://github.com/avivsinai/agent-message-queue/issues/589)) ([715e364](https://github.com/avivsinai/agent-message-queue/commit/715e3640c97683980349df0cdab8f2503fbeaf27))
* **launchapi:** advertise only platform-callable compatibility features ([#593](https://github.com/avivsinai/agent-message-queue/issues/593)) ([5f29ec3](https://github.com/avivsinai/agent-message-queue/commit/5f29ec3127ddff6a381e904c88a6b7875c94df2b))
* **launchapi:** reject duplicate JSON keys at every depth with a bounded typed strict decoder ([#595](https://github.com/avivsinai/agent-message-queue/issues/595)) ([da2720d](https://github.com/avivsinai/agent-message-queue/commit/da2720dc98b6dfbac65133f7a820970dcbd5515f))
* **launch:** bind apply authorization and reconcile to the authorized target and identities ([#596](https://github.com/avivsinai/agent-message-queue/issues/596)) ([94e2112](https://github.com/avivsinai/agent-message-queue/commit/94e2112c43934a790316545d019464f95d058d6a))
* **launch:** check raw and resolved paths for amq executable containment ([#605](https://github.com/avivsinai/agent-message-queue/issues/605)) ([5363654](https://github.com/avivsinai/agent-message-queue/commit/53636540eb323a24a4b576d07d359ff0567ef414))
* **launch:** close only exact acknowledged backend resources and reconstruct full reclaim identity ([#606](https://github.com/avivsinai/agent-message-queue/issues/606)) ([8a4b2e1](https://github.com/avivsinai/agent-message-queue/commit/8a4b2e1f4127a7f4b3815e3c2a7b4c9aeb41b017))
* **launch:** contain wrappers and the amq launcher to non-project paths and validate before capabilities ([#592](https://github.com/avivsinai/agent-message-queue/issues/592)) ([a028344](https://github.com/avivsinai/agent-message-queue/commit/a0283441d1aed3cd6e1c554e046f5e66cb51f54b))
* **launch:** journal managed tmux joins and always clean tickets on definite pre-create failure ([#600](https://github.com/avivsinai/agent-message-queue/issues/600)) ([3fab628](https://github.com/avivsinai/agent-message-queue/commit/3fab628714cfcb6dbf817fd5b509966ac952fede))
* **launch:** keep mint conversations pending until provider start is acknowledged ([#602](https://github.com/avivsinai/agent-message-queue/issues/602)) ([2a187c8](https://github.com/avivsinai/agent-message-queue/commit/2a187c848fae5da6dff1e91e3f0c120797508ae9))
* **launch:** make execution policy trust-bearing and reject unsafe initial input ([#587](https://github.com/avivsinai/agent-message-queue/issues/587)) ([40fa964](https://github.com/avivsinai/agent-message-queue/commit/40fa964abf34fa68af6278bc1abbdcd8474ef64d))
* **launch:** make lease release retryable and notify/revert lease-bounded ([#585](https://github.com/avivsinai/agent-message-queue/issues/585)) ([71bef84](https://github.com/avivsinai/agent-message-queue/commit/71bef84ac8708a020978d0809847fb7cb02b8bf1))
* **launch:** persist exact ghostty candidates and refuse changed recovery markers ([#601](https://github.com/avivsinai/agent-message-queue/issues/601)) ([13f91cf](https://github.com/avivsinai/agent-message-queue/commit/13f91cf1de01fca8c94fa7792ee7eb09cd143a46))
* **launch:** refuse undecided apply, map unsupported create, and require exact journal identities ([#591](https://github.com/avivsinai/agent-message-queue/issues/591)) ([1efb5e8](https://github.com/avivsinai/agent-message-queue/commit/1efb5e8e163c0798229fec2eaacc94ba362fd372))
* **launch:** report committed/uncertain mutation dispositions for apply and lifecycle ([#598](https://github.com/avivsinai/agent-message-queue/issues/598)) ([d20ac7f](https://github.com/avivsinai/agent-message-queue/commit/d20ac7fe90934681640dcfbf659e18127b7e5430))
* **launch:** require reprepare for schema-1 apply with runnable participants ([#603](https://github.com/avivsinai/agent-message-queue/issues/603)) ([3a56076](https://github.com/avivsinai/agent-message-queue/commit/3a56076f71c620134b06a20c1418f549eaf153f3))
* **launch:** return a coherent snapshot when the lifecycle binding changes during inspect ([#597](https://github.com/avivsinai/agent-message-queue/issues/597)) ([5d316aa](https://github.com/avivsinai/agent-message-queue/commit/5d316aaeb34c4cbb0d2867e9ce50e31d8a40a3f6))
* **setup:** default the Cursor command to agent with cursor-agent as legacy alias ([#599](https://github.com/avivsinai/agent-message-queue/issues/599)) ([8f4144c](https://github.com/avivsinai/agent-message-queue/commit/8f4144ccbb45e50e75db02a21a2f0b18e53ab86d))
* **wake:** generation CAS for retire and fail-closed darwin signaling ([#616](https://github.com/avivsinai/agent-message-queue/issues/616)) ([10ee1ec](https://github.com/avivsinai/agent-message-queue/commit/10ee1eca7c60761c56c85fb9995645b09b954f5b))
* **wake:** report uncertain terminal progress after text lands instead of replaying ([#607](https://github.com/avivsinai/agent-message-queue/issues/607)) ([7ae3acf](https://github.com/avivsinai/agent-message-queue/commit/7ae3acf8209c35da770de6daba24a69424e569ac))
* **wake:** run restart preflight outside the lifecycle guard with CAS republication ([#610](https://github.com/avivsinai/agent-message-queue/issues/610)) ([47ebb27](https://github.com/avivsinai/agent-message-queue/commit/47ebb27781a1b736e48c39e66e54025e4a7acccf))

## [0.65.2](https://github.com/avivsinai/agent-message-queue/compare/v0.65.1...v0.65.2) (2026-08-18)


### Bug Fixes

* **keepalive:** bound session-start watchdog by a sleep seam, not wall clock ([#582](https://github.com/avivsinai/agent-message-queue/issues/582)) ([38595d0](https://github.com/avivsinai/agent-message-queue/commit/38595d0f3ae7bb2a77753b64965186a21f07e02f))
* **keepalive:** make reattach timing deterministic via seams ([#584](https://github.com/avivsinai/agent-message-queue/issues/584)) ([c68a135](https://github.com/avivsinai/agent-message-queue/commit/c68a135d7e71a62098d1b8ad429a269a84fde666))

## [0.65.1](https://github.com/avivsinai/agent-message-queue/compare/v0.65.0...v0.65.1) (2026-08-18)


### Bug Fixes

* **launch:** refuse --apply with --prepare before requiring --plan ([#580](https://github.com/avivsinai/agent-message-queue/issues/580)) ([2e419cb](https://github.com/avivsinai/agent-message-queue/commit/2e419cb09f4bfa9842cd1bfd66eee0b4ba1ddb2a))

## [0.65.0](https://github.com/avivsinai/agent-message-queue/compare/v0.64.1...v0.65.0) (2026-08-18)


### Features

* **wake:** classify a stale wake whose binary directory is gone ([#575](https://github.com/avivsinai/agent-message-queue/issues/575)) ([64408e4](https://github.com/avivsinai/agent-message-queue/commit/64408e4d55188029225cab16e2ec2590347bb2ed))
* **wake:** stage darwin restart images under the machine-local state dir ([#577](https://github.com/avivsinai/agent-message-queue/issues/577)) ([2d599e8](https://github.com/avivsinai/agent-message-queue/commit/2d599e8fb3c09adb74a5e98d56c4f8b4095cde8b))


### Bug Fixes

* **launch:** bind wrapper identity into tickets and harden strict decode ([#578](https://github.com/avivsinai/agent-message-queue/issues/578)) ([fe23bc4](https://github.com/avivsinai/agent-message-queue/commit/fe23bc4254f83cf37927a62df28744ee1b8dc1f9))

## [0.64.1](https://github.com/avivsinai/agent-message-queue/compare/v0.64.0...v0.64.1) (2026-08-18)


### Bug Fixes

* **wake:** reclaim a darwin restart stage whose parent directory is gone ([#572](https://github.com/avivsinai/agent-message-queue/issues/572)) ([acd67b9](https://github.com/avivsinai/agent-message-queue/commit/acd67b982a6343e192ebe550ab943217bbf551ef))

## [0.64.0](https://github.com/avivsinai/agent-message-queue/compare/v0.63.3...v0.64.0) (2026-08-18)


### Features

* **launchapi:** add base_root authority with planned base creation ([#564](https://github.com/avivsinai/agent-message-queue/issues/564)) ([fbe05b1](https://github.com/avivsinai/agent-message-queue/commit/fbe05b1e9d12ec2bd4965bff442e64b18371e3ca))
* **launchapi:** add initial_input and tool-policy grammar ([#562](https://github.com/avivsinai/agent-message-queue/issues/562)) ([6cd6353](https://github.com/avivsinai/agent-message-queue/commit/6cd6353d8432e8fcc1c9cf72bf2722fce928c5f3))
* **launchapi:** add on_live keep|refuse with per-member dispositions ([#565](https://github.com/avivsinai/agent-message-queue/issues/565)) ([2f91cf2](https://github.com/avivsinai/agent-message-queue/commit/2f91cf2987b13c248aa9c31120d794365e979818))
* **launchapi:** add typed placement with negotiation and preview ([55287d4](https://github.com/avivsinai/agent-message-queue/commit/55287d45b217de1c46cd8611ed420fdd9afcbeab))
* **launchapi:** add typed wrapper pre-exec with trust-bound argv ([#568](https://github.com/avivsinai/agent-message-queue/issues/568)) ([a6b8b8f](https://github.com/avivsinai/agent-message-queue/commit/a6b8b8f15ae70ee953c16e2380615ac7d5d8c989))
* **launchapi:** bind and persist caller context in subject and evidence ([#566](https://github.com/avivsinai/agent-message-queue/issues/566)) ([0ef3371](https://github.com/avivsinai/agent-message-queue/commit/0ef3371ad0ad44b2d8c4ea49dedca51750937292))
* **launchapi:** bind provider executable identity into prepare subject ([#567](https://github.com/avivsinai/agent-message-queue/issues/567)) ([a466fd5](https://github.com/avivsinai/agent-message-queue/commit/a466fd5fd567ef2d0c73e59d58abc9f3ef810859))
* **launchapi:** record subject_schema and advertise contract 0.61.1 ([#559](https://github.com/avivsinai/agent-message-queue/issues/559)) ([0b00d9f](https://github.com/avivsinai/agent-message-queue/commit/0b00d9f29567b67b93123564ff4f8357a1ce953c))
* **launch:** bind placement to owned resources with marker-auth close ([#561](https://github.com/avivsinai/agent-message-queue/issues/561)) ([b532f1c](https://github.com/avivsinai/agent-message-queue/commit/b532f1c7f698d4a79139ad1ba1f74bd1aa681bd7))


### Bug Fixes

* **cli:** reject trailing JSON on launch --placement ([55287d4](https://github.com/avivsinai/agent-message-queue/commit/55287d45b217de1c46cd8611ed420fdd9afcbeab))

## [0.63.3](https://github.com/avivsinai/agent-message-queue/compare/v0.63.2...v0.63.3) (2026-08-18)


### Bug Fixes

* **wake:** inject stop preparer for fixture tests ([#551](https://github.com/avivsinai/agent-message-queue/issues/551)) ([13bba2a](https://github.com/avivsinai/agent-message-queue/commit/13bba2adcf01e42b480670828ae866fa6f4642ed))

## [0.63.2](https://github.com/avivsinai/agent-message-queue/compare/v0.63.1...v0.63.2) (2026-08-17)


### Bug Fixes

* **symphony:** select managed fragment bounds once for detect and inject ([f20cdcb](https://github.com/avivsinai/agent-message-queue/commit/f20cdcb1bb991f97cb0e1334e93f12a57eaccb98))

## [0.63.1](https://github.com/avivsinai/agent-message-queue/compare/v0.63.0...v0.63.1) (2026-08-17)


### Bug Fixes

* **dlq:** verify purge content under the envelope lock ([#545](https://github.com/avivsinai/agent-message-queue/issues/545)) ([e499e67](https://github.com/avivsinai/agent-message-queue/commit/e499e67b053d5a6fcf8344bd988afaccbeda4f1f))
* **init:** provision reserved user mailbox so fresh queue passes doctor ([#539](https://github.com/avivsinai/agent-message-queue/issues/539)) ([776a13d](https://github.com/avivsinai/agent-message-queue/commit/776a13dd6134e39198635a48c986aa5810f5f739))
* **wake:** confirm SIGKILL with a 3s window, not 100ms SIGTERM grace ([#540](https://github.com/avivsinai/agent-message-queue/issues/540)) ([d77d8b1](https://github.com/avivsinai/agent-message-queue/commit/d77d8b1cd152000fbdbc166ecfc33df451b8d622))

## [0.63.0](https://github.com/avivsinai/agent-message-queue/compare/v0.62.0...v0.63.0) (2026-08-17)


### Features

* **launch:** add cursor-agent capture adapter ([#526](https://github.com/avivsinai/agent-message-queue/issues/526)) ([3289365](https://github.com/avivsinai/agent-message-queue/commit/3289365eeec80eff6061021d9179158b0e000757))
* **launch:** add managed cmux backend ([b505360](https://github.com/avivsinai/agent-message-queue/commit/b5053606afa600cdab50e2f0f8ecea32305d4716))
* **launch:** add managed Ghostty backend ([083e43b](https://github.com/avivsinai/agent-message-queue/commit/083e43b87b224508307d85fd5482d7c87977ab2e))
* **launch:** capture Codex identity through an adapter-owned notify hook ([#529](https://github.com/avivsinai/agent-message-queue/issues/529)) ([532c414](https://github.com/avivsinai/agent-message-queue/commit/532c4149d6dfd8dc18e63615c65e6529ea720d89))
* **launch:** no_action aggregate and --require-agent; document symlink trust boundary ([#524](https://github.com/avivsinai/agent-message-queue/issues/524)) ([be5ae39](https://github.com/avivsinai/agent-message-queue/commit/be5ae3924243992c1998cf4ff2ef18b1ad8eda03))


### Bug Fixes

* **build:** embed the same bare semver as GoReleaser ([d837886](https://github.com/avivsinai/agent-message-queue/commit/d8378869ac13cc11b75d7f46320d4cb3ededde56))
* **keepalive:** identify cmux surfaces by UUID when tty is absent ([056cc56](https://github.com/avivsinai/agent-message-queue/commit/056cc56f799775252925d1ea687be20601eaf575))
* **launch:** close Ghostty create orphans and pin DefaultBackends ([083e43b](https://github.com/avivsinai/agent-message-queue/commit/083e43b87b224508307d85fd5482d7c87977ab2e))
* **launch:** parse cmux OK workspace ack and keep operator focus ([b505360](https://github.com/avivsinai/agent-message-queue/commit/b5053606afa600cdab50e2f0f8ecea32305d4716))
* **launch:** pin cmux protocol 2 and orphan-close on create timeout ([b505360](https://github.com/avivsinai/agent-message-queue/commit/b5053606afa600cdab50e2f0f8ecea32305d4716))
* **launch:** send cmux input with workspace and restore selection ([b505360](https://github.com/avivsinai/agent-message-queue/commit/b5053606afa600cdab50e2f0f8ecea32305d4716))
* **release:** look up the exact release tag instead of scanning the releases list ([#535](https://github.com/avivsinai/agent-message-queue/issues/535)) ([0317640](https://github.com/avivsinai/agent-message-queue/commit/03176403d3b967c4ad194e167075c5b076841c74))

## [0.62.0](https://github.com/avivsinai/agent-message-queue/compare/v0.61.0...v0.62.0) (2026-08-17)


### Features

* **launchapi:** Apply with atomic roster provisioning and no-replace session publication ([#520](https://github.com/avivsinai/agent-message-queue/issues/520)) ([a9bbbeb](https://github.com/avivsinai/agent-message-queue/commit/a9bbbeb675a2d2fe6199ab628a771227c198ac00))
* **launchapi:** public launch intent contract with fail-closed codecs ([#517](https://github.com/avivsinai/agent-message-queue/issues/517)) ([87050d6](https://github.com/avivsinai/agent-message-queue/commit/87050d6e3de017136a3418512e8cdab22cd24f3c))
* **launchapi:** public lifecycle API and immutable capture evidence ([#522](https://github.com/avivsinai/agent-message-queue/issues/522)) ([0867c13](https://github.com/avivsinai/agent-message-queue/commit/0867c13f3014d748cb5248ffd08587d82368f903))
* **launchapi:** zero-write Prepare with typed required actions ([#519](https://github.com/avivsinai/agent-message-queue/issues/519)) ([d8fb934](https://github.com/avivsinai/agent-message-queue/commit/d8fb934f8e43c5e8bf48ebf21bbb3150729b642e))
* **launch:** exact-root coop exec emission with typed execution options ([#521](https://github.com/avivsinai/agent-message-queue/issues/521)) ([b17e8a7](https://github.com/avivsinai/agent-message-queue/commit/b17e8a7b2bd9b8ef6a56dee2f1e9018e220551a8))
* **launch:** public CLI plan workflow, golden parity, and end-to-end matrix ([#523](https://github.com/avivsinai/agent-message-queue/issues/523)) ([fc89b1f](https://github.com/avivsinai/agent-message-queue/commit/fc89b1f819cd2fd5c81370ec0b48f505d1f223ac))


### Dependencies

* bump actions/attest from 4.2.1 to 4.2.2 ([#505](https://github.com/avivsinai/agent-message-queue/issues/505)) ([38aad4a](https://github.com/avivsinai/agent-message-queue/commit/38aad4ab5f391233708754c2084f92356939f1f3))

## [0.61.0](https://github.com/avivsinai/agent-message-queue/compare/v0.60.5...v0.61.0) (2026-08-14)


### Features

* **cli:** add amq launch and session resume reconciliation engine ([#502](https://github.com/avivsinai/agent-message-queue/issues/502)) ([2df983a](https://github.com/avivsinai/agent-message-queue/commit/2df983a6e19bfb1e2acff8382bdcb67865ebcfa2)), closes [#480](https://github.com/avivsinai/agent-message-queue/issues/480)
* **cli:** add amq setup preview-then-commit porcelain ([#500](https://github.com/avivsinai/agent-message-queue/issues/500)) ([fb723fe](https://github.com/avivsinai/agent-message-queue/commit/fb723fe5d73552d93d511c575e39832b2adb88a9))
* **cli:** add exit code 6 (action_required) and launch aggregate precedence ([#493](https://github.com/avivsinai/agent-message-queue/issues/493)) ([ca96060](https://github.com/avivsinai/agent-message-queue/commit/ca960605a3a1b430cbf4dd6f7f17b6f1a987192b))
* **cli:** add session create and session list commands ([#496](https://github.com/avivsinai/agent-message-queue/issues/496)) ([cb96416](https://github.com/avivsinai/agent-message-queue/commit/cb964164104c0ff58de201939d541d32adee86c1))
* **cli:** add stateless setup preview with digest-gated apply ([#513](https://github.com/avivsinai/agent-message-queue/issues/513)) ([01fd066](https://github.com/avivsinai/agent-message-queue/commit/01fd0667a4ba1148994516f4950a2df18d1505f2))
* **coop:** honor declared default_session and deprecate exec creation paths ([#501](https://github.com/avivsinai/agent-message-queue/issues/501)) ([2cb22fa](https://github.com/avivsinai/agent-message-queue/commit/2cb22fa895a9ab48bcb9a0a86e38a56db713e3ee))
* **launch:** add backend contract, commands plan_only backend, and conformance skeleton ([#498](https://github.com/avivsinai/agent-message-queue/issues/498)) ([5a5073a](https://github.com/avivsinai/agent-message-queue/commit/5a5073ad82f49c5932e78dd18885bf588f672427))
* **launch:** add harness adapter contract and tier-1 identity adapters ([#497](https://github.com/avivsinai/agent-message-queue/issues/497)) ([84d0fa2](https://github.com/avivsinai/agent-message-queue/commit/84d0fa28f3a315f55b39dfc58ebad96f6396401f))
* **launch:** add managed tmux backend with journal-backed recovery ([#514](https://github.com/avivsinai/agent-message-queue/issues/514)) ([5fd0750](https://github.com/avivsinai/agent-message-queue/commit/5fd0750193d18c3b809408a288d3659e91df5af6))
* **launch:** add managed-create recovery journal and execution acknowledgement ([#510](https://github.com/avivsinai/agent-message-queue/issues/510)) ([26f6b6c](https://github.com/avivsinai/agent-message-queue/commit/26f6b6cfe113ee3b46beb495320fb379507151fc)), closes [#480](https://github.com/avivsinai/agent-message-queue/issues/480)
* **launch:** add session launch lease with handle locks and lease-gated binding writes ([#499](https://github.com/avivsinai/agent-message-queue/issues/499)) ([64c232f](https://github.com/avivsinai/agent-message-queue/commit/64c232ff64d3a79eab5bc102e02014bb5aebc255))
* **launch:** add versioned launch plan, binding, and trust contracts ([#495](https://github.com/avivsinai/agent-message-queue/issues/495)) ([1b9c0f3](https://github.com/avivsinai/agent-message-queue/commit/1b9c0f35c7b4df23fd4a79af6a312e80a5d0bb12))


### Bug Fixes

* **launch:** bind execution trust digest to session and root identity ([#511](https://github.com/avivsinai/agent-message-queue/issues/511)) ([7159908](https://github.com/avivsinai/agent-message-queue/commit/71599084ecc5daeebc9ebda821c6119485514070))
* **launch:** gate capture-mode planning on declared capabilities ([#512](https://github.com/avivsinai/agent-message-queue/issues/512)) ([51d9218](https://github.com/avivsinai/agent-message-queue/commit/51d921895e11e9ec5ec1d562cdcb3d73eb02ac64))
* **launch:** gate conversation continuity on execution evidence ([#508](https://github.com/avivsinai/agent-message-queue/issues/508)) ([6bf355e](https://github.com/avivsinai/agent-message-queue/commit/6bf355e788417e743c5a31a6ebbebe4e05533b5b))

## [0.60.5](https://github.com/avivsinai/agent-message-queue/compare/v0.60.4...v0.60.5) (2026-08-13)


### Bug Fixes

* **coop:** refuse provisioning into non-queue roots and resolve the binary first ([#491](https://github.com/avivsinai/agent-message-queue/issues/491)) ([2b69010](https://github.com/avivsinai/agent-message-queue/commit/2b69010efcd7311f353818b4ab027d5bb837261d))

## [0.60.4](https://github.com/avivsinai/agent-message-queue/compare/v0.60.3...v0.60.4) (2026-08-12)


### Bug Fixes

* **fsq:** reconcile windows claim residue when the source name is already gone ([#490](https://github.com/avivsinai/agent-message-queue/issues/490)) ([037794a](https://github.com/avivsinai/agent-message-queue/commit/037794a69c8ec44cc318a53568b9cf49d21f02fc))
* **wake:** verify lock machine identity instead of drifting hostname ([#488](https://github.com/avivsinai/agent-message-queue/issues/488)) ([449b49e](https://github.com/avivsinai/agent-message-queue/commit/449b49ed4270673db5131dd3fe67ed05e3b32bdf))

## [0.60.3](https://github.com/avivsinai/agent-message-queue/compare/v0.60.2...v0.60.3) (2026-08-11)


### Bug Fixes

* **fsq:** make concurrent drain claims exclusive on Windows ([#486](https://github.com/avivsinai/agent-message-queue/issues/486)) ([60a819f](https://github.com/avivsinai/agent-message-queue/commit/60a819f1045be0a079d1598c281438ff00550769))

## [0.60.2](https://github.com/avivsinai/agent-message-queue/compare/v0.60.1...v0.60.2) (2026-08-11)


### Bug Fixes

* **ci:** isolate git env in fixture tests and pre-push hook ([#482](https://github.com/avivsinai/agent-message-queue/issues/482)) ([9c973f6](https://github.com/avivsinai/agent-message-queue/commit/9c973f6b240d15bb25e9a769bf79e010c87c5837))

## [0.60.1](https://github.com/avivsinai/agent-message-queue/compare/v0.60.0...v0.60.1) (2026-08-10)


### Bug Fixes

* **wake:** reuse detached external injectors safely ([#478](https://github.com/avivsinai/agent-message-queue/issues/478)) ([9a343d5](https://github.com/avivsinai/agent-message-queue/commit/9a343d5c0817c99bcc3ad421c095c9acdea2e720))

## [0.60.0](https://github.com/avivsinai/agent-message-queue/compare/v0.59.1...v0.60.0) (2026-08-07)


### Features

* **wake:** retain bounded refused self-upgrade history ([4290592](https://github.com/avivsinai/agent-message-queue/commit/4290592cbbdb761d28b38b6e7938968d4776089b))


### Bug Fixes

* **wake:** preserve pending restart after notify race ([4290592](https://github.com/avivsinai/agent-message-queue/commit/4290592cbbdb761d28b38b6e7938968d4776089b))

## [0.59.1](https://github.com/avivsinai/agent-message-queue/compare/v0.59.0...v0.59.1) (2026-08-07)


### Bug Fixes

* **keepalive:** isolate degraded cmux ownership ([#473](https://github.com/avivsinai/agent-message-queue/issues/473)) ([38933f8](https://github.com/avivsinai/agent-message-queue/commit/38933f87661e5e2a5c07076b11fa50dc69828cb7))
* **wake:** recover stalled self-upgrades ([#474](https://github.com/avivsinai/agent-message-queue/issues/474)) ([6f894a7](https://github.com/avivsinai/agent-message-queue/commit/6f894a7e39c01c8d065bc31e13eacdb5817098f1))

## [0.59.0](https://github.com/avivsinai/agent-message-queue/compare/v0.58.0...v0.59.0) (2026-08-07)


### Features

* **wake:** automatically adopt newer installed images ([#471](https://github.com/avivsinai/agent-message-queue/issues/471)) ([441bc0d](https://github.com/avivsinai/agent-message-queue/commit/441bc0d13c1e9eea3e022a4df2b484187fc85315))

## [0.58.0](https://github.com/avivsinai/agent-message-queue/compare/v0.57.3...v0.58.0) (2026-08-07)


### Features

* **keepalive:** refresh stale wake images ([#460](https://github.com/avivsinai/agent-message-queue/issues/460)) ([2db7c55](https://github.com/avivsinai/agent-message-queue/commit/2db7c554592b30b11c0b930c9d9a80fc706a73ac))

## [0.57.3](https://github.com/avivsinai/agent-message-queue/compare/v0.57.2...v0.57.3) (2026-08-07)


### Bug Fixes

* **wake:** harden restart control plane ([#468](https://github.com/avivsinai/agent-message-queue/issues/468)) ([73cbbe9](https://github.com/avivsinai/agent-message-queue/commit/73cbbe9428db509e8d54cd282a2356e34d09ed80))

## [0.57.2](https://github.com/avivsinai/agent-message-queue/compare/v0.57.1...v0.57.2) (2026-08-07)


### Bug Fixes

* **test:** restore portable wake helper ([#466](https://github.com/avivsinai/agent-message-queue/issues/466)) ([e6e47aa](https://github.com/avivsinai/agent-message-queue/commit/e6e47aa74cde6409313071c1a7386cd1f0780cb5))

## [0.57.1](https://github.com/avivsinai/agent-message-queue/compare/v0.57.0...v0.57.1) (2026-08-07)


### Bug Fixes

* **release:** enforce Skild alias ownership ([#463](https://github.com/avivsinai/agent-message-queue/issues/463)) ([8352211](https://github.com/avivsinai/agent-message-queue/commit/83522110a53b50acd88e4301ec9c4b76c49cba3f))

## [0.57.0](https://github.com/avivsinai/agent-message-queue/compare/v0.56.1...v0.57.0) (2026-08-07)


### Features

* **wake:** add agent-safe self restart ([#461](https://github.com/avivsinai/agent-message-queue/issues/461)) ([61ef16e](https://github.com/avivsinai/agent-message-queue/commit/61ef16ed477012f9cc1c7ec1a27bd56f3fcd53bc))

## [0.56.1](https://github.com/avivsinai/agent-message-queue/compare/v0.56.0...v0.56.1) (2026-08-07)


### Bug Fixes

* **wake:** skip Codex LF prelude for submit-only reminders ([#458](https://github.com/avivsinai/agent-message-queue/issues/458)) ([f28a298](https://github.com/avivsinai/agent-message-queue/commit/f28a298965e5018f6d968668cee0b44a4dcf91bf))

## [0.56.0](https://github.com/avivsinai/agent-message-queue/compare/v0.55.0...v0.56.0) (2026-08-07)


### Features

* **wake:** derive Darwin mapped image identity ([#454](https://github.com/avivsinai/agent-message-queue/issues/454)) ([bd23d70](https://github.com/avivsinai/agent-message-queue/commit/bd23d70288618d31987e7173068951d93232ba65))


### Dependencies

* bump actions/attest from 4.2.0 to 4.2.1 ([#455](https://github.com/avivsinai/agent-message-queue/issues/455)) ([edcede7](https://github.com/avivsinai/agent-message-queue/commit/edcede77ed9ebea215251c3caec5cce6a65c6495))

## [0.55.0](https://github.com/avivsinai/agent-message-queue/compare/v0.54.0...v0.55.0) (2026-08-06)


### Features

* **keepalive:** add integrated wake supervisor ([#294](https://github.com/avivsinai/agent-message-queue/issues/294)) ([2b5b6fc](https://github.com/avivsinai/agent-message-queue/commit/2b5b6fc91a848e29c3ff18b703818ccb134d5c1c))

## [0.54.0](https://github.com/avivsinai/agent-message-queue/compare/v0.53.0...v0.54.0) (2026-08-06)


### Features

* **wake:** acknowledge injected doorbells with --retry-until injected ([#424](https://github.com/avivsinai/agent-message-queue/issues/424)) ([96a872b](https://github.com/avivsinai/agent-message-queue/commit/96a872b5c6ad593112c6123c0180574f3326ed12))

## [0.53.0](https://github.com/avivsinai/agent-message-queue/compare/v0.52.6...v0.53.0) (2026-08-06)


### Features

* **wake:** enforce fail-closed bound-state reads ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** gate bound-lock mutations and document rollback ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** publish state-bound locks for new claims ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))


### Bug Fixes

* **doctor:** fail closed on root-wide wake quarantine scan errors ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** apply submit-only reminder nudge to all injecting wakes, not just owner-bound ([#449](https://github.com/avivsinai/agent-message-queue/issues/449)) ([a179217](https://github.com/avivsinai/agent-message-queue/commit/a1792171690aaf8480cf4e21943acb0c65df6c68))
* **wake:** close P2b review contract gaps ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** name a runnable orphan-target remedy ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** quarantine orphan lifecycle artifacts ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** reconcile bound prepared projections ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** reject ambiguous lock JSON ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** retire exact claims durably ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** retry bound state observation failures ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))
* **wake:** surface inconclusive doctor target reads ([82fc2ae](https://github.com/avivsinai/agent-message-queue/commit/82fc2ae57552eebcbebe6b935d896b3f37df4395))

## [0.52.6](https://github.com/avivsinai/agent-message-queue/compare/v0.52.5...v0.52.6) (2026-08-06)


### Bug Fixes

* **ci:** capture output before grep -q in smoke test to avoid SIGPIPE flake ([#442](https://github.com/avivsinai/agent-message-queue/issues/442)) ([cd8777e](https://github.com/avivsinai/agent-message-queue/commit/cd8777edfc44b9fc8f84faf33b15a18a2c843c2c))
* **test:** make reload-transport FD-leak check immune to concurrent descriptor churn ([#447](https://github.com/avivsinai/agent-message-queue/issues/447)) ([eaccc52](https://github.com/avivsinai/agent-message-queue/commit/eaccc52907acc923312b7c2409e27e095dc85725)), closes [#444](https://github.com/avivsinai/agent-message-queue/issues/444)
* **wake:** nudge submit instead of re-typing reminder payloads ([#445](https://github.com/avivsinai/agent-message-queue/issues/445)) ([bf3eeda](https://github.com/avivsinai/agent-message-queue/commit/bf3eedaaa546c61564aae05dc84bbb1ee8a5b484))

## [0.52.5](https://github.com/avivsinai/agent-message-queue/compare/v0.52.4...v0.52.5) (2026-08-05)


### Bug Fixes

* **wake:** guard readiness publication on the capability path ([#420](https://github.com/avivsinai/agent-message-queue/issues/420)) ([8295405](https://github.com/avivsinai/agent-message-queue/commit/8295405751a64b2677add01aa77607b3f43e1234))
* **wake:** retry the retained-inbox kqueue wait on EINTR ([#422](https://github.com/avivsinai/agent-message-queue/issues/422)) ([c32199f](https://github.com/avivsinai/agent-message-queue/commit/c32199f59c33851d25c742e9a466ec0941577c62)), closes [#421](https://github.com/avivsinai/agent-message-queue/issues/421)

## [0.52.4](https://github.com/avivsinai/agent-message-queue/compare/v0.52.3...v0.52.4) (2026-08-05)


### Bug Fixes

* **doctor:** report darwin wakes running deleted images ([#438](https://github.com/avivsinai/agent-message-queue/issues/438)) ([#439](https://github.com/avivsinai/agent-message-queue/issues/439)) ([6fdab50](https://github.com/avivsinai/agent-message-queue/commit/6fdab5093e88816de530e3540eef5ca668a83a26))

## [0.52.3](https://github.com/avivsinai/agent-message-queue/compare/v0.52.2...v0.52.3) (2026-08-05)


### Bug Fixes

* **upgrade:** guard Homebrew-owned paths by prefix ownership ([#435](https://github.com/avivsinai/agent-message-queue/issues/435)) ([1f5169c](https://github.com/avivsinai/agent-message-queue/commit/1f5169cd34c87eeceb9db89fa54f758e358c4385))

## [0.52.2](https://github.com/avivsinai/agent-message-queue/compare/v0.52.1...v0.52.2) (2026-08-05)


### Bug Fixes

* **doctor:** correlate unread backlog with proven notifier absence ([#430](https://github.com/avivsinai/agent-message-queue/issues/430)) ([085ddeb](https://github.com/avivsinai/agent-message-queue/commit/085ddebed0457f0911ca71d8b0af2d5332230ed3))
* **wake:** bound doorbell reminders per undrained cohort ([#428](https://github.com/avivsinai/agent-message-queue/issues/428)) ([2cefc16](https://github.com/avivsinai/agent-message-queue/commit/2cefc1662dd46364465f52dc354bb5072c93bed8))

## [0.52.1](https://github.com/avivsinai/agent-message-queue/compare/v0.52.0...v0.52.1) (2026-08-04)


### Bug Fixes

* **coop:** bootstrap AMQ queue at Git worktree top when unconfigured ([#429](https://github.com/avivsinai/agent-message-queue/issues/429)) ([2f3b2a5](https://github.com/avivsinai/agent-message-queue/commit/2f3b2a5d7821f3b0f5953dbc5268d946627a2658))

## [0.52.0](https://github.com/avivsinai/agent-message-queue/compare/v0.51.1...v0.52.0) (2026-08-02)


### Features

* **wake:** add inert .wake.state document primitives ([#415](https://github.com/avivsinai/agent-message-queue/issues/415)) ([fbc574a](https://github.com/avivsinai/agent-message-queue/commit/fbc574a8d2b26b2526dfae5d9c5c87408007ac39))
* **wake:** decompose resume authority and add reload endpoint ([#405](https://github.com/avivsinai/agent-message-queue/issues/405)) ([e4b6c17](https://github.com/avivsinai/agent-message-queue/commit/e4b6c1742b4c587abf9c00d2eb3b3d4cf1c346ce))
* **wake:** dual-write state from legacy mutations ([#416](https://github.com/avivsinai/agent-message-queue/issues/416)) ([1d16b1e](https://github.com/avivsinai/agent-message-queue/commit/1d16b1e82c34451997ab100ad84d6d0e883c706a))
* **wake:** prefer state document on validated dual-read ([#417](https://github.com/avivsinai/agent-message-queue/issues/417)) ([acd9e35](https://github.com/avivsinai/agent-message-queue/commit/acd9e35511f0d5f13c9ed68349929bfcf488cecf))
* **wake:** route session guards through decision table ([#412](https://github.com/avivsinai/agent-message-queue/issues/412)) ([6619399](https://github.com/avivsinai/agent-message-queue/commit/661939938923e7be8d807b02ea183bbac775bdf1))

The new `.wake.state` document ships in three P2a compatibility stages: inert
storage primitives, legacy-first shadow writes, and validated dual-read that
silently falls back to the legacy files whenever the document does not match
the live legacy publication. Legacy files remain authoritative through P2a;
these stages do not activate self-resume, change the legacy lock ABI, or add
migration machinery. The Linux reload transport is an unadvertised,
refusal-only seam in this release; it adds no reload command, candidate custody,
self-exec, or ready capability. Session routing now shares one explicit guard
table through the `internal/sessionguard` package; the extraction preserves the
existing routing outcomes and command-line contract.

### Documentation

* **wake:** specify the authoritative `.wake.state` lifecycle, commit protocol, invariants, and crash matrix ([#407](https://github.com/avivsinai/agent-message-queue/issues/407), [#414](https://github.com/avivsinai/agent-message-queue/issues/414)). These documents define forward contracts; they do not by themselves activate new runtime behavior.


### Tests

* **wake:** add a crash-contract regression net across publication boundaries ([#409](https://github.com/avivsinai/agent-message-queue/issues/409)). This is test-only coverage of the existing fail-closed publication contract.
* **wake:** make detached-child cleanup unconditional, including `setsid` process groups. This is test-harness hygiene; production behavior is unchanged.
* **wake:** pin schema-1 check output byte-for-byte and protect the P0 legacy lock keys, diagnostic fields and enums, exit status, and read-only behavior ([#411](https://github.com/avivsinai/agent-message-queue/issues/411)). This golden suite protects the existing ABI; it does not introduce an ABI change.

## [0.51.1](https://github.com/avivsinai/agent-message-queue/compare/v0.51.0...v0.51.1) (2026-08-01)


### Bug Fixes

* **wake:** retry torn lock reads during acquisition ([#403](https://github.com/avivsinai/agent-message-queue/issues/403)) ([48901d1](https://github.com/avivsinai/agent-message-queue/commit/48901d1e58aacf2d60c1d6c759077da353065714))

## [0.51.0](https://github.com/avivsinai/agent-message-queue/compare/v0.50.1...v0.51.0) (2026-08-01)


### Features

* **wake:** add self-resume protocol foundation ([#389](https://github.com/avivsinai/agent-message-queue/issues/389)) ([595241c](https://github.com/avivsinai/agent-message-queue/commit/595241c9447c786f8161551e968d41df96a12640))
* **wake:** add versioned check schema ([#391](https://github.com/avivsinai/agent-message-queue/issues/391)) ([3024aec](https://github.com/avivsinai/agent-message-queue/commit/3024aec6c7ae48bbf78859ede14da248a5b471e6))
* **wake:** classify reload advertisement ([#392](https://github.com/avivsinai/agent-message-queue/issues/392)) ([6f3b3d4](https://github.com/avivsinai/agent-message-queue/commit/6f3b3d40a4fecbb288b61cc67717beb532852d54))

Schema v2 had not shipped before this release, so its `reload` field was
additive to a pre-release contract; schema 1 and default JSON bytes remain
unchanged. `reload: advertised` is structural metadata only: it means a live,
identity-confirmed wake has a structurally valid resume advertisement, not that
the wake is reloadable. No wake started by this release advertises it yet:
Darwin requires launch-bound image evidence (Wave 3), and Linux requires the
Wave 2 control endpoint. The field ships as forward schema only. This release
adds no reload command, transport, quiescence claim, or execution permission.
It also does not ship a general agent-safe wake restart; that remains tracked
in [#356](https://github.com/avivsinai/agent-message-queue/issues/356).


### Bug Fixes

* **routing:** honor verified sessionless root pin ([#397](https://github.com/avivsinai/agent-message-queue/issues/397)) ([9331546](https://github.com/avivsinai/agent-message-queue/commit/9331546896600929411f82cd2e486cb5839854e7)), closes [#350](https://github.com/avivsinai/agent-message-queue/issues/350)
* **wake:** bind resume advertisements to trusted agent ([#400](https://github.com/avivsinai/agent-message-queue/issues/400)) ([1578501](https://github.com/avivsinai/agent-message-queue/commit/1578501f43a5698c33c670fed0dc7c78fef268f8))
* **wake:** bind resume claims to exact evidence ([#399](https://github.com/avivsinai/agent-message-queue/issues/399)) ([3da2f32](https://github.com/avivsinai/agent-message-queue/commit/3da2f32d3c5fe1d65a4a9233470f102024fea97d))
* **wake:** corroborate Darwin process image ([#395](https://github.com/avivsinai/agent-message-queue/issues/395)) ([3dd1987](https://github.com/avivsinai/agent-message-queue/commit/3dd1987eaa76a8d008b5f13a35b34c4e7b1172d1))
* **wake:** preserve attention retry decay ([#393](https://github.com/avivsinai/agent-message-queue/issues/393)) ([f8a8d81](https://github.com/avivsinai/agent-message-queue/commit/f8a8d81b83293b1945c6b6377cb650cd2722868c))

[#377](https://github.com/avivsinai/agent-message-queue/issues/377) is fully
closed: generation-exclusivity fencing landed in
[#383](https://github.com/avivsinai/agent-message-queue/pull/383) and
[#385](https://github.com/avivsinai/agent-message-queue/pull/385); cadence
accumulation and current-cohort rendering at the retained retry deadline landed
in [#393](https://github.com/avivsinai/agent-message-queue/pull/393). For the
#393 cadence change, durable inbox completion and terminal-input delivery
semantics are unchanged.


### Tests

* **coop:** pin auto-init fixture isolation ([#396](https://github.com/avivsinai/agent-message-queue/pull/396)) ([2c388d5](https://github.com/avivsinai/agent-message-queue/commit/2c388d5c6aabeab416e8c55750410b1bea1049c3)), closes [#376](https://github.com/avivsinai/agent-message-queue/issues/376). This is hostile-context regression coverage for containment already fixed by [#346](https://github.com/avivsinai/agent-message-queue/pull/346), not a new production routing change.
* **send:** make strict replacement race deterministic ([#394](https://github.com/avivsinai/agent-message-queue/pull/394)) ([6cba0a1](https://github.com/avivsinai/agent-message-queue/commit/6cba0a1b013b3d8f79a84f146deff7c8005cfe74)), closes [#381](https://github.com/avivsinai/agent-message-queue/issues/381). This replaces a FIFO/timeout race in the test harness with a deterministic seam; the production send path is unchanged.

## [0.50.1](https://github.com/avivsinai/agent-message-queue/compare/v0.50.0...v0.50.1) (2026-07-31)


### Bug Fixes

* **send:** refuse routed physical self-delivery ([#386](https://github.com/avivsinai/agent-message-queue/issues/386)) ([9454eb1](https://github.com/avivsinai/agent-message-queue/commit/9454eb1a094264c2552ea1981687abee51a4c53a))
* **wake:** fence cohort attention by generation ([#385](https://github.com/avivsinai/agent-message-queue/issues/385)) ([47a8b73](https://github.com/avivsinai/agent-message-queue/commit/47a8b731457ecad6ca259dad80f699c21e1bf913))
* **wake:** harden check evidence and restart advice ([#388](https://github.com/avivsinai/agent-message-queue/issues/388)) ([2f20e94](https://github.com/avivsinai/agent-message-queue/commit/2f20e94b17bd5ed3b2dafe1debf9dd673e8df1df))
* **wake:** reject incoherent repair observations ([#387](https://github.com/avivsinai/agent-message-queue/issues/387)) ([744c681](https://github.com/avivsinai/agent-message-queue/commit/744c681b676319c142a08e41280b6cad5b08d23e))
* **wake:** silence superseded attention ([#383](https://github.com/avivsinai/agent-message-queue/issues/383)) ([2e9883c](https://github.com/avivsinai/agent-message-queue/commit/2e9883c30d9438c34ed62d76bcccc197ecfffc9e))

#383 and #385 close the generation-exclusivity portion of known issue #377: a superseded wake generation can no longer emit peer or operator attention, and inconclusive evidence never silences a healthy wake.
The cadence-accumulation portion of #377 (attention re-announce ladder while an agent is not draining) remains open.

## [0.50.0](https://github.com/avivsinai/agent-message-queue/compare/v0.49.13...v0.50.0) (2026-07-31)


### Features

* **wake:** expose a read-only restart capability probe ([#379](https://github.com/avivsinai/agent-message-queue/issues/379)) ([2d1ef6b](https://github.com/avivsinai/agent-message-queue/commit/2d1ef6b5bb5a57d8196ba12414cd64f5f6a4f23e))

`amq wake check` reports whether a wake can be safely restarted as
`agent_safe`, `operator_only`, or `unavailable`, with an exact next action. It
diagnoses restart capability; it does not restart a wake. Existing wakes remain
`operator_only`: they cannot be replaced in place and still require their
owning terminal or supervisor. Agent-safe restart remains tracked in
[#356](https://github.com/avivsinai/agent-message-queue/issues/356).


### Bug Fixes

* **send:** refuse ambiguous self-delivery ([#378](https://github.com/avivsinai/agent-message-queue/issues/378)) ([9f5e1fc](https://github.com/avivsinai/agent-message-queue/commit/9f5e1fc77970411df6194559b88065cda97e1b28)), closes [#357](https://github.com/avivsinai/agent-message-queue/issues/357)

### Known Issues

* **wake attention exclusivity ([#377](https://github.com/avivsinai/agent-message-queue/issues/377)):**
  terminal-input delivery remains count-independent and bounded, and controlled
  testing confirmed that pending messages remain intact across attention
  re-announcements: no message is dropped, discarded, or suppressed. The
  separate attention channel still re-announces on its 30-second-to-15-minute
  cadence and pulls its deadline forward on new arrivals, so repeated notices
  can accumulate while an agent is not draining. Independently, a superseded
  wake generation is correctly barred from terminal input but can still emit
  attention. These are open notification cadence and generation-exclusivity
  defects, not delivery-loss defects.


### Dependencies

* bump actions/checkout from 7.0.0 to 7.0.1 ([#371](https://github.com/avivsinai/agent-message-queue/issues/371)) ([16edd6c](https://github.com/avivsinai/agent-message-queue/commit/16edd6cca9212b78a55ed20e8ce441b8ede42d5e))

## [0.49.13](https://github.com/avivsinai/agent-message-queue/compare/v0.49.12...v0.49.13) (2026-07-31)


### Bug Fixes

* **wake:** keep admitted delivery self-healing ([#372](https://github.com/avivsinai/agent-message-queue/issues/372)) ([037aa60](https://github.com/avivsinai/agent-message-queue/commit/037aa60ed32ec58cef109e98f54461eff09c6a99))
* **wake:** keep inconclusive ownership retryable ([#372](https://github.com/avivsinai/agent-message-queue/issues/372)) ([037aa60](https://github.com/avivsinai/agent-message-queue/commit/037aa60ed32ec58cef109e98f54461eff09c6a99))
* **wake:** preserve live renamed wake locks ([#372](https://github.com/avivsinai/agent-message-queue/issues/372)) ([037aa60](https://github.com/avivsinai/agent-message-queue/commit/037aa60ed32ec58cef109e98f54461eff09c6a99))

## [0.49.12](https://github.com/avivsinai/agent-message-queue/compare/v0.49.11...v0.49.12) (2026-07-30)


### Bug Fixes

* **ci:** require justification for removed wake tests ([70fe085](https://github.com/avivsinai/agent-message-queue/commit/70fe085872530ea799c4e33bf079a8a3d703dc18))
* **coop:** refuse live wake conflicts immediately ([70fe085](https://github.com/avivsinai/agent-message-queue/commit/70fe085872530ea799c4e33bf079a8a3d703dc18))
* **doctor:** report foreign live wake ownership ([70fe085](https://github.com/avivsinai/agent-message-queue/commit/70fe085872530ea799c4e33bf079a8a3d703dc18))
* **wake:** keep transient delivery failures retryable ([70fe085](https://github.com/avivsinai/agent-message-queue/commit/70fe085872530ea799c4e33bf079a8a3d703dc18))
* **wake:** preserve authoritative recovery ([#369](https://github.com/avivsinai/agent-message-queue/issues/369)) ([0acad72](https://github.com/avivsinai/agent-message-queue/commit/0acad72bb8fd4ee9a44ad94163b5070d38ae7dac))
* **wake:** restore rate-limited attention retries ([#366](https://github.com/avivsinai/agent-message-queue/issues/366)) ([637f11e](https://github.com/avivsinai/agent-message-queue/commit/637f11e893f474ce9aaf55d5903649ea3d5ce2c3))

## [0.49.11](https://github.com/avivsinai/agent-message-queue/compare/v0.49.10...v0.49.11) (2026-07-30)


### Bug Fixes

* **wake:** preserve retry delivery guarantees ([27923be](https://github.com/avivsinai/agent-message-queue/commit/27923be925733b4e7d57fdc82a2ca57b1a716fc5))
* **wake:** suppress repeated retry attention ([61149dc](https://github.com/avivsinai/agent-message-queue/commit/61149dc5ba4d78b598dacd617d9862b1ad86b61a))
* **wake:** surface owner lifecycle failures ([#358](https://github.com/avivsinai/agent-message-queue/issues/358)) ([5c8a971](https://github.com/avivsinai/agent-message-queue/commit/5c8a971f15ca9fb44784cdac1360ced0c5785269))

## [0.49.10](https://github.com/avivsinai/agent-message-queue/compare/v0.49.9...v0.49.10) (2026-07-29)


### Bug Fixes

* **cli:** reject flag-shaped handles while preserving legacy read-only inspection ([1be7cd8](https://github.com/avivsinai/agent-message-queue/commit/1be7cd80b4b3df8ce9108e488429eb0abb67d961))
* **upgrade:** report stale wakes across the active AMQ base tree after upgrade ([1be7cd8](https://github.com/avivsinai/agent-message-queue/commit/1be7cd80b4b3df8ce9108e488429eb0abb67d961))
* **wake:** preserve usable legacy raw wakes during orphan checks ([1be7cd8](https://github.com/avivsinai/agent-message-queue/commit/1be7cd80b4b3df8ce9108e488429eb0abb67d961))
* **wake:** re-announce pending doorbells without stacking input turns ([1be7cd8](https://github.com/avivsinai/agent-message-queue/commit/1be7cd80b4b3df8ce9108e488429eb0abb67d961))

## [0.49.9](https://github.com/avivsinai/agent-message-queue/compare/v0.49.8...v0.49.9) (2026-07-28)


### Bug Fixes

* **wake:** coalesce pending co-op doorbells ([#348](https://github.com/avivsinai/agent-message-queue/issues/348)) ([1ed2b3b](https://github.com/avivsinai/agent-message-queue/commit/1ed2b3b26e194dccfd5a6ef5f40f2a631724298a))

## [0.49.8](https://github.com/avivsinai/agent-message-queue/compare/v0.49.7...v0.49.8) (2026-07-28)


### Bug Fixes

* **routing:** unify root authority and fail closed on ambiguous Git contexts ([5bf4247](https://github.com/avivsinai/agent-message-queue/commit/5bf4247ae2d19a25a393d02116f62bdad8b8e39c))
* **dlq:** serialize retries and preserve terminal audit state ([5bf4247](https://github.com/avivsinai/agent-message-queue/commit/5bf4247ae2d19a25a393d02116f62bdad8b8e39c))
* **federation:** refuse symlinked source roots ([5bf4247](https://github.com/avivsinai/agent-message-queue/commit/5bf4247ae2d19a25a393d02116f62bdad8b8e39c))
* **watch:** refuse replaced mailbox roots ([5bf4247](https://github.com/avivsinai/agent-message-queue/commit/5bf4247ae2d19a25a393d02116f62bdad8b8e39c))

## [0.49.7](https://github.com/avivsinai/agent-message-queue/compare/v0.49.6...v0.49.7) (2026-07-27)


### Bug Fixes

* **doctor:** expose structured base backlog hints ([#341](https://github.com/avivsinai/agent-message-queue/issues/341)) ([6484837](https://github.com/avivsinai/agent-message-queue/commit/648483747811d4714761bbb9a44729b39f8d72d0))
* **doctor:** warn on stale wake binaries ([#342](https://github.com/avivsinai/agent-message-queue/issues/342)) ([0a9c2d6](https://github.com/avivsinai/agent-message-queue/commit/0a9c2d67c71d08739a52fb5fc943ccc9ed4593eb))
* **release:** reconcile published labels idempotently ([#344](https://github.com/avivsinai/agent-message-queue/issues/344)) ([5c0c4e7](https://github.com/avivsinai/agent-message-queue/commit/5c0c4e702ead5dfe37be63f471f1722ccfb7d0b2))
* **send:** complete destination mailbox before delivery ([#339](https://github.com/avivsinai/agent-message-queue/issues/339)) ([f7be8b7](https://github.com/avivsinai/agent-message-queue/commit/f7be8b7191ab61c3dbed83107e29b032dca9fc73))
* **send:** make mailbox recovery self-healing ([fab4c76](https://github.com/avivsinai/agent-message-queue/commit/fab4c76af2734610c157fe8996a6c7d8ed037000))
* **upgrade:** refuse Homebrew-managed binaries ([#340](https://github.com/avivsinai/agent-message-queue/issues/340)) ([d1b04db](https://github.com/avivsinai/agent-message-queue/commit/d1b04db8a01d15fbb32bf29e8f6fa75fd5821be1))

## [0.49.6](https://github.com/avivsinai/agent-message-queue/compare/v0.49.5...v0.49.6) (2026-07-27)


### Bug Fixes

* **coop:** provision the full roster where `coop exec` reads while preserving base compatibility mailboxes ([#332](https://github.com/avivsinai/agent-message-queue/issues/332)) ([6236c7a](https://github.com/avivsinai/agent-message-queue/commit/6236c7ae1a87f6ef9507df91f3636049d6482059))
* **coop:** refuse session symlinks instead of redirecting mailbox writes through them ([#332](https://github.com/avivsinai/agent-message-queue/issues/332)) ([6236c7a](https://github.com/avivsinai/agent-message-queue/commit/6236c7ae1a87f6ef9507df91f3636049d6482059))
* **coop:** report base-root backlog from session consumer paths and `doctor --ops` ([#332](https://github.com/avivsinai/agent-message-queue/issues/332)) ([6236c7a](https://github.com/avivsinai/agent-message-queue/commit/6236c7ae1a87f6ef9507df91f3636049d6482059))

## [0.49.5](https://github.com/avivsinai/agent-message-queue/compare/v0.49.4...v0.49.5) (2026-07-27)


### Bug Fixes

* **coop:** preserve configured agents on init reruns ([#330](https://github.com/avivsinai/agent-message-queue/issues/330)) ([3424c7b](https://github.com/avivsinai/agent-message-queue/commit/3424c7b5f8262443345c8faaecc335e62f8d518d))

## [0.49.4](https://github.com/avivsinai/agent-message-queue/compare/v0.49.3...v0.49.4) (2026-07-27)


### Bug Fixes

* **wake:** recover partial takeovers with duplicate warning ([#328](https://github.com/avivsinai/agent-message-queue/issues/328)) ([7684772](https://github.com/avivsinai/agent-message-queue/commit/76847726b82e9668bf5a487b5d8f9e33ba1f5c7e))

## [0.49.3](https://github.com/avivsinai/agent-message-queue/compare/v0.49.2...v0.49.3) (2026-07-27)


### Bug Fixes

* **wake:** resolve Darwin wake TTYs so same-terminal replacement works ([#326](https://github.com/avivsinai/agent-message-queue/issues/326)) ([996e329](https://github.com/avivsinai/agent-message-queue/commit/996e3297bba7b2e43f0be1da244cff080a1bade6))
* **wake:** recover live raw coop takeovers ([#326](https://github.com/avivsinai/agent-message-queue/issues/326)) ([996e329](https://github.com/avivsinai/agent-message-queue/commit/996e3297bba7b2e43f0be1da244cff080a1bade6))
* **wake:** enable guarded live-wake recovery on Linux ([#326](https://github.com/avivsinai/agent-message-queue/issues/326)) ([996e329](https://github.com/avivsinai/agent-message-queue/commit/996e3297bba7b2e43f0be1da244cff080a1bade6))

## [0.49.2](https://github.com/avivsinai/agent-message-queue/compare/v0.49.1...v0.49.2) (2026-07-27)


### Bug Fixes

* deliver wake attention in Ghostty ([#324](https://github.com/avivsinai/agent-message-queue/issues/324)) ([82c28ba](https://github.com/avivsinai/agent-message-queue/commit/82c28ba83d56cc39bd3b6893b262db389e769cb4))
* safely reclaim blocking coop wake locks ([#322](https://github.com/avivsinai/agent-message-queue/issues/322)) ([e5f98c6](https://github.com/avivsinai/agent-message-queue/commit/e5f98c6631e660b5ea68dcb77dda5b4e33e2cf00))

## [0.49.1](https://github.com/avivsinai/agent-message-queue/compare/v0.49.0...v0.49.1) (2026-07-27)


### Bug Fixes

* **hooks:** guard Stop blocks by message content ([#318](https://github.com/avivsinai/agent-message-queue/issues/318)) ([bc18f97](https://github.com/avivsinai/agent-message-queue/commit/bc18f97113d3df2091cd9c7aa2d6d2d915266b6b))
* **hooks:** recover incomplete session context ([#319](https://github.com/avivsinai/agent-message-queue/issues/319)) ([2b02729](https://github.com/avivsinai/agent-message-queue/commit/2b027298a21b21609f6e8ec3d8c4d3b810913b20))
* **release:** reconcile labels after attestation failure ([#308](https://github.com/avivsinai/agent-message-queue/issues/308)) ([3fc28a7](https://github.com/avivsinai/agent-message-queue/commit/3fc28a7ed2553d1b0c4ba5217c6cbecd618e36db))
* **wake:** correct interrupt and repair guidance ([#313](https://github.com/avivsinai/agent-message-queue/issues/313)) ([ce3a6f8](https://github.com/avivsinai/agent-message-queue/commit/ce3a6f8249f00a29432956ada05bf779f4a25da1))
* **wake:** defer injection after max hold ([#314](https://github.com/avivsinai/agent-message-queue/issues/314)) ([d3f92db](https://github.com/avivsinai/agent-message-queue/commit/d3f92db49e720c31c4ce2ff5df828a50e8ec66c1))
* **wake:** make periodic capability checks honest ([#320](https://github.com/avivsinai/agent-message-queue/issues/320)) ([4b9bc8d](https://github.com/avivsinai/agent-message-queue/commit/4b9bc8d1caf7d73b2872242485d3aa60fcfcd4ee))
* **wake:** require consecutive quiet samples ([#315](https://github.com/avivsinai/agent-message-queue/issues/315)) ([a68d9b2](https://github.com/avivsinai/agent-message-queue/commit/a68d9b241c8909eccf39afd8a0e8f523641e873a))
* **wake:** retry held notifications after pgrp handoff ([#310](https://github.com/avivsinai/agent-message-queue/issues/310)) ([f015d8b](https://github.com/avivsinai/agent-message-queue/commit/f015d8bfc9c5cf56d3aefbb3d4ff7c6700bcc9a2))
* **wake:** use fixed standalone doorbell ([#317](https://github.com/avivsinai/agent-message-queue/issues/317)) ([3641d5e](https://github.com/avivsinai/agent-message-queue/commit/3641d5e82cf852ed1861982bbf3d59c86f08abda))

## [0.49.0](https://github.com/avivsinai/agent-message-queue/compare/v0.48.0...v0.49.0) (2026-07-26)


### Features

* **trace:** join message lifecycle evidence ([#307](https://github.com/avivsinai/agent-message-queue/issues/307)) ([e9cbd34](https://github.com/avivsinai/agent-message-queue/commit/e9cbd348b4af0cf03fc69a34195e4020fd9dea89))


### Bug Fixes

* **doctor:** add discovered mailbox remedies ([#305](https://github.com/avivsinai/agent-message-queue/issues/305)) ([4c4057d](https://github.com/avivsinai/agent-message-queue/commit/4c4057db305fbc6deb8660001947514e6febfc9f))

## [0.48.0](https://github.com/avivsinai/agent-message-queue/compare/v0.47.3...v0.48.0) (2026-07-26)


### Features

* **wake:** probe TIOCSTI capability and degrade to a non-input notifier ([#302](https://github.com/avivsinai/agent-message-queue/issues/302)) ([ac89fa5](https://github.com/avivsinai/agent-message-queue/commit/ac89fa566985eb5b5d5817ddce8b172fb68d1934))


### Bug Fixes

* **doctor:** report and repair malformed mailbox layout ([#304](https://github.com/avivsinai/agent-message-queue/issues/304)) ([9a9ec0f](https://github.com/avivsinai/agent-message-queue/commit/9a9ec0facaf15e1cae98b63d80da52c92f8c623b))

## [0.47.3](https://github.com/avivsinai/agent-message-queue/compare/v0.47.2...v0.47.3) (2026-07-26)


### Bug Fixes

* **cli:** reject stray leaf arguments ([#293](https://github.com/avivsinai/agent-message-queue/issues/293)) ([9bd6c1a](https://github.com/avivsinai/agent-message-queue/commit/9bd6c1a95cab0f1633aeaf2acfedde662b12ab24))
* **install:** verify release checksums fail closed ([#291](https://github.com/avivsinai/agent-message-queue/issues/291)) ([321881c](https://github.com/avivsinai/agent-message-queue/commit/321881c81cf1c1c540f4556737369dd1b8304c56))
* **wake:** admit wake when an unverified generic lock cannot be proven ([#301](https://github.com/avivsinai/agent-message-queue/issues/301)) ([d177948](https://github.com/avivsinai/agent-message-queue/commit/d1779485f982c73f257ce6db2372e242ef909fcb))
* **wake:** close wake terminal descriptors on exec ([#300](https://github.com/avivsinai/agent-message-queue/issues/300)) ([e4db6ea](https://github.com/avivsinai/agent-message-queue/commit/e4db6ea11669aa9174e0e6398c56926fb3ed957e))
* **wake:** make interrupt injection opt-in ([#299](https://github.com/avivsinai/agent-message-queue/issues/299)) ([bf11814](https://github.com/avivsinai/agent-message-queue/commit/bf11814b004d57ed619a6a6df6134cfe0d121a3a))

## [0.47.2](https://github.com/avivsinai/agent-message-queue/compare/v0.47.1...v0.47.2) (2026-07-26)


### Bug Fixes

* **wake:** keep terminal authority stable during tty activity ([0a62b1a](https://github.com/avivsinai/agent-message-queue/commit/0a62b1a5126e5dfa51bd80adbc212920d4295c0a))

## [0.47.1](https://github.com/avivsinai/agent-message-queue/compare/v0.47.0...v0.47.1) (2026-07-24)


### Bug Fixes

* **wake:** harden coop owner lifecycle ([#288](https://github.com/avivsinai/agent-message-queue/issues/288)) ([9f0d7b8](https://github.com/avivsinai/agent-message-queue/commit/9f0d7b88126f5067ac065050cbc22836c34420db))
* **wake:** make repair continuity fail closed ([327f474](https://github.com/avivsinai/agent-message-queue/commit/327f47469ef7008c7d3c0d8d133d2a3778d9ae86))


### Dependencies

* bump actions/attest from 4.1.1 to 4.2.0 ([#274](https://github.com/avivsinai/agent-message-queue/issues/274)) ([d1332d4](https://github.com/avivsinai/agent-message-queue/commit/d1332d41e97458c96f9b6842761c4e6c980bd264))
* bump actions/setup-go from 6.5.0 to 7.0.0 ([#275](https://github.com/avivsinai/agent-message-queue/issues/275)) ([7309635](https://github.com/avivsinai/agent-message-queue/commit/7309635cf802dd79b129a7593149990563c01685))
* bump actions/setup-node from 6.4.0 to 7.0.0 ([#276](https://github.com/avivsinai/agent-message-queue/issues/276)) ([29bd9a6](https://github.com/avivsinai/agent-message-queue/commit/29bd9a624dce1ea80a29ad5f0beae1329fa6a31e))

## [0.47.0](https://github.com/avivsinai/agent-message-queue/compare/v0.46.0...v0.47.0) (2026-07-24)


### Features

* **wake:** add identity-safe owner-bound lifecycle ([#277](https://github.com/avivsinai/agent-message-queue/issues/277)) ([84ea950](https://github.com/avivsinai/agent-message-queue/commit/84ea9508faa673d70870bd004b73e2bb19c5c5b0))


### Bug Fixes

* **ci:** skip release-please on release-commit pushes to avoid tag race ([#271](https://github.com/avivsinai/agent-message-queue/issues/271)) ([e37067a](https://github.com/avivsinai/agent-message-queue/commit/e37067a91b4447c3ed99bf647b71e7ec9dbf3824))

## [0.46.0](https://github.com/avivsinai/agent-message-queue/compare/v0.45.0...v0.46.0) (2026-07-22)


### Features

* **wake:** add --baseline-existing so a starting agent isn't injected with backlog ([#267](https://github.com/avivsinai/agent-message-queue/issues/267)) ([ee0fc46](https://github.com/avivsinai/agent-message-queue/commit/ee0fc460234f8c71a94fd2213a9d4bb2d55ece94))

## [0.45.0](https://github.com/avivsinai/agent-message-queue/compare/v0.44.0...v0.45.0) (2026-07-21)


### Features

* **fsq:** fd-confined message delivery via os.Root capability ([#257](https://github.com/avivsinai/agent-message-queue/issues/257)) ([059a076](https://github.com/avivsinai/agent-message-queue/commit/059a0763b66b8b9f848a10fc46352376fa43ecf0))
* **wake:** add amq wake retire for identity-safe inject-via stop ([#256](https://github.com/avivsinai/agent-message-queue/issues/256)) ([a57dba9](https://github.com/avivsinai/agent-message-queue/commit/a57dba96f44ef05794275ea5abfc28f5d1c78ebc))
* **wake:** Darwin cooperative unix-socket shutdown for inject-via wakes ([#254](https://github.com/avivsinai/agent-message-queue/issues/254)) ([6d66a20](https://github.com/avivsinai/agent-message-queue/commit/6d66a205236ef205e6a8dc76117ee736fc021ba3))


### Bug Fixes

* **delivery:** report indeterminate-durability commits + capability-relative reads ([#261](https://github.com/avivsinai/agent-message-queue/issues/261)) ([63cc42f](https://github.com/avivsinai/agent-message-queue/commit/63cc42f2652c709aae33c75c286d82407fd74b6c))
* **wake:** close cooperative-stop duplicate-injection window and harden Darwin lifecycle ([#260](https://github.com/avivsinai/agent-message-queue/issues/260)) ([8d6e6f4](https://github.com/avivsinai/agent-message-queue/commit/8d6e6f46a646228f18e4507bf3db95aaad6c34e1))

## [0.44.0](https://github.com/avivsinai/agent-message-queue/compare/v0.43.1...v0.44.0) (2026-07-21)


### Features

* **cli:** add Grok coop support ([#240](https://github.com/avivsinai/agent-message-queue/issues/240)) ([fb024f2](https://github.com/avivsinai/agent-message-queue/commit/fb024f2c5aec3fe6dad4d53779125af21d1faa59)), closes [#218](https://github.com/avivsinai/agent-message-queue/issues/218)
* **cli:** tri-state tree identity, physical pins, and authority de-laundering ([#252](https://github.com/avivsinai/agent-message-queue/issues/252)) ([6ef0e6d](https://github.com/avivsinai/agent-message-queue/commit/6ef0e6df1177ccf6009a04bf9359f723ea9ea0d3))
* **wake:** Linux pidfd wake termination capability ([#251](https://github.com/avivsinai/agent-message-queue/issues/251)) ([e528d76](https://github.com/avivsinai/agent-message-queue/commit/e528d766e375c084df832fa1164209633f5c7e3f))
* **wake:** refuse live raw Darwin wake orphans instead of bare-PID kill ([#253](https://github.com/avivsinai/agent-message-queue/issues/253)) ([77ac2e5](https://github.com/avivsinai/agent-message-queue/commit/77ac2e51d995f9dfef998bdf969431fbd5858c1d))
* **wake:** serialize wake lifecycle under permanent guard with generation-bound readiness ([#250](https://github.com/avivsinai/agent-message-queue/issues/250)) ([ca4cdb4](https://github.com/avivsinai/agent-message-queue/commit/ca4cdb420dac98c499563061f2bdffdd50739acc))


### Bug Fixes

* **cli:** advertise claude-code swarm type in help and sync CLI docs ([#243](https://github.com/avivsinai/agent-message-queue/issues/243)) ([927d825](https://github.com/avivsinai/agent-message-queue/commit/927d825094eb0aeb73b5b35532f26abc557fac8d))
* **cli:** clarify Grok skill discovery docs and coop next-steps hint ([#242](https://github.com/avivsinai/agent-message-queue/issues/242)) ([07eee13](https://github.com/avivsinai/agent-message-queue/commit/07eee133cb7e290c673180586fdde7a4a7d90818))
* **wake:** adopt tri-state identity classification for wake locks ([#247](https://github.com/avivsinai/agent-message-queue/issues/247)) ([c28bb2a](https://github.com/avivsinai/agent-message-queue/commit/c28bb2ab220f86250b79d7a531907cc05ffb74ad))
* **wake:** enforce exact wake-mode compatibility ([#246](https://github.com/avivsinai/agent-message-queue/issues/246)) ([8153b8a](https://github.com/avivsinai/agent-message-queue/commit/8153b8af39eccfedd36994058bd1ba2523bceb5f))
* **wake:** require exact injector identity for inject-via wake reuse ([#248](https://github.com/avivsinai/agent-message-queue/issues/248)) ([4871088](https://github.com/avivsinai/agent-message-queue/commit/4871088a944d7f2f2cac0ee13b8c3838b1ef01a5))


### Dependencies

* bump golang.org/x/term from 0.44.0 to 0.45.0 ([#239](https://github.com/avivsinai/agent-message-queue/issues/239)) ([9ff9c1d](https://github.com/avivsinai/agent-message-queue/commit/9ff9c1daa4e84109399102fb81d320c26b87e9fc))

## [0.43.1](https://github.com/avivsinai/agent-message-queue/compare/v0.43.0...v0.43.1) (2026-07-14)


### Bug Fixes

* **cli:** close cross-tree guard bypass in root classification ([#231](https://github.com/avivsinai/agent-message-queue/issues/231)) ([774f568](https://github.com/avivsinai/agent-message-queue/commit/774f568efc656a3c57ed7c4c48ee5022f4e415d9))
* **wake:** harden Darwin boot identity and zombie detection ([#236](https://github.com/avivsinai/agent-message-queue/issues/236)) ([ae776b8](https://github.com/avivsinai/agent-message-queue/commit/ae776b8210292b92b10658221455176a3c46cf4e))

## [0.43.0](https://github.com/avivsinai/agent-message-queue/compare/v0.42.1...v0.43.0) (2026-07-11)


### Features

* **doctor:** detect mailbox divergence across worktrees ([#228](https://github.com/avivsinai/agent-message-queue/issues/228)) ([db99e78](https://github.com/avivsinai/agent-message-queue/commit/db99e78f7fccd414dccc5199fde8ac3685ae9a58)), closes [#207](https://github.com/avivsinai/agent-message-queue/issues/207)
* **presence:** distinguish notifier liveness from activity ([#230](https://github.com/avivsinai/agent-message-queue/issues/230)) ([a8d9b8f](https://github.com/avivsinai/agent-message-queue/commit/a8d9b8fd5a9cace05252fe5882e2a092cb0d15f8)), closes [#206](https://github.com/avivsinai/agent-message-queue/issues/206)

## [0.42.1](https://github.com/avivsinai/agent-message-queue/compare/v0.42.0...v0.42.1) (2026-07-11)


### Bug Fixes

* **session:** refuse cross-session mailbox access and surface sibling backlogs ([#224](https://github.com/avivsinai/agent-message-queue/issues/224)) ([#225](https://github.com/avivsinai/agent-message-queue/issues/225)) ([57a296e](https://github.com/avivsinai/agent-message-queue/commit/57a296e0ecd77bf8b73a5c065f2a151260ef0a06))

## [0.42.0](https://github.com/avivsinai/agent-message-queue/compare/v0.41.1...v0.42.0) (2026-07-11)


### Features

* **wake:** add zero-input notification mode ([#221](https://github.com/avivsinai/agent-message-queue/issues/221)) ([3d3376f](https://github.com/avivsinai/agent-message-queue/commit/3d3376faa603829580418bec044a79064e36af81))

  `amq wake --inject-mode none` now provides an AMQ-enforced zero-input mode
  for permission-prompt workflows: normal notices go to wake stderr, urgent
  interrupts emit one bell plus the stderr notice instead of Ctrl+C, and the
  mode needs neither TIOCSTI nor a controlling TTY. It fails closed when
  combined with `--inject-via`, `--inject-arg`, or `--inject-cmd`; `coop exec`
  exposes the mode through `--wake-inject-mode` and refuses to satisfy an
  explicit `none` request by reusing a wake whose zero-input mode cannot be
  proven. Documentation now warns that every input-injecting mode can activate
  a focused permission/approval dialog and that input deferral cannot detect
  modal state (closes [#216](https://github.com/avivsinai/agent-message-queue/issues/216)).


### Bug Fixes

* skip changelog gate on Dependabot PR author, not only event actor ([#219](https://github.com/avivsinai/agent-message-queue/issues/219)) ([fc87a86](https://github.com/avivsinai/agent-message-queue/commit/fc87a861e92b9df041cd10158657c424a87139cd))

  CI changelog gate no longer fails Dependabot PRs after a maintainer updates
  the branch: a manual `gh pr update-branch` makes the maintainer the
  synchronize-event actor, so the actor-based skip stopped applying. The gate
  now also skips on the PR author (`pull_request.user.login`), GitHub's
  documented Dependabot-detection pattern, which stays `dependabot[bot]`
  regardless of who updates the branch.

## [0.41.1] - 2026-07-10
### Fixed

- `amq wake` raw injection submits again in fast-reading TUIs (codex-tui, busy
  Claude Code): the v0.41.0 drain-wait completes within microseconds when the
  TUI is actively reading, so the submit CR landed inside the TUI's paste-burst
  window and was inserted as a pasted newline instead of pressing Enter. The
  injector now holds the submit key for a 150ms settle delay after the text
  drains (clearing codex-tui's 120ms Enter-suppress window) and restores the
  second rescue submit on the same spacing (a no-op when the first already
  submitted), skipping the rescue only when the first is provably still queued.
- `amq wake` injects a single LF prelude before the submit CR for codex
  targets: in the reproduced Ghostty wake path with codex-tui's kitty keyboard
  enhancement active, a bare `\r` did not submit at any tested delay; the LF
  routes through codex-tui's Ctrl-J binding, which flushes and clears
  paste-burst state before the CR lands (the prelude newline is trimmed from
  the submitted payload). Raw-mode injection deliberately stays single-byte —
  TIOCSTI delivers one byte per ioctl, so a multi-byte escape sequence (such as
  the kitty CSI-u Enter) can be split by reader scheduling into a lone ESC,
  which a TUI parses as the Escape key and cancels an active turn. Claude Code
  targets keep the plain `\r` submit with no prelude.

### Security

- Bumped the Go toolchain to 1.25.12 to pick up the GO-2026-5856 fix
  (Encrypted Client Hello privacy leak in crypto/tls).


## [0.41.0] - 2026-07-08
### Added

- `amq reply --wait-for <stage> --wait-timeout <duration>` blocks on the
  recipient's delivery receipt, mirroring `amq send --wait-for`, so reply
  delivery can be confirmed instead of assumed.
- `amq who` text output now prints a `Base root:` header naming the tree it is
  reading, so per-root `active`/`stale` presence is not mistaken for global
  liveness when the same session name exists in another root (JSON output is
  unchanged).

### Fixed

- `amq wake` raw TIOCSTI injection now waits for the terminal input queue to
  drain after writing notification text, then injects a single carriage return,
  preventing Ghostty/Claude Code from intermittently receiving text and Enter
  in one paste-shaped stdin chunk (#208).
- `make lint` now uses a checkout-local golangci-lint cache, preventing stale
  analyzer results from deleted git worktrees from leaking into future lint runs
  and failing pre-push checks (#199).
- `amq coop exec` now pins the session root to an absolute path before
  starting wake and exporting `AM_ROOT`/`AM_BASE_ROOT`. A relative root
  (e.g. from the `.agent-mail` default) re-resolved against every future cwd
  of the agent process, silently splitting one session name into
  per-directory mailbox trees across git worktrees — peers on the "same"
  session could not see each other and sends queued where nobody was reading.
- `amq env` shell output (plain and `--export`) now emits absolute
  `AM_ROOT`/`AM_BASE_ROOT` values for the same reason: these exports exist to
  pin a terminal to one mailbox, and a relative export re-splits per cwd
  (JSON output is unchanged).


## [0.40.0] - 2026-07-05
### Added

- `amq coop init --no-gitignore` now leaves `.gitignore` unchanged, for users
  who manage ignore rules globally or manually (#173, closes #172).
- `amq coop exec --no-gitignore` passes the gitignore opt-out through auto-init,
  so `coop exec` can start a session without modifying `.gitignore` (#192,
  closes #179).
- Contributor workflow: pull requests now require a `CHANGELOG.md` Unreleased
  entry unless skipped by Dependabot, release branches, or the `no-changelog`,
  `docs`, or `chore` labels (#182).

### Changed

- `amq wake --help` no longer lists internal readiness-coordination flags;
  managed wake startup flows can still pass them (#189).
- Bump `github.com/coder/websocket` from 1.8.14 to 1.8.15 (#169)
- Bump `actions/checkout` from 6.0.3 to 7.0.0 (#170)

### Fixed

- Hardened message, DLQ-envelope, and receipt parsing by rejecting queue files
  that are themselves symlinks or non-regular files before reading them (#186).
- Inbox and DLQ operations now reject malformed or non-canonical `.md` queue
  filenames at queue boundaries (#185).
- Wake metadata and readiness writes now refuse symlinked destination files and
  install atomically with fsync (#187).
- Wake identity mismatches now stay `unverified` unless AMQ can prove the
  recorded PID is not an `amq wake` process (#187).
- `amq wake --inject-via` now accepts symlinked executables, such as
  Homebrew-installed injectors, by resolving them before validation; validation,
  persistence, and execution all use the resolved physical path (closes #197).
- On Windows, atomic file writes now replace existing files atomically instead
  of temporarily deleting the destination during rename retries (#188).
- Atomic queue-file writes now fail with `io.ErrShortWrite` if the filesystem
  reports success after writing only part of the file (#184).
- Contributor workflow: pre-push smoke tests no longer write synthetic release
  refs into the caller repository when run from a git hook (#196, closes #195).
- Test-only: wake tests now create their sandboxes under the physical
  repository path, so symlink-spelled checkouts no longer fail loop/inject-via
  assertions (#194, closes #193).
- Test-only: made inject-via wake notification tests deterministic by replacing
  shell-redirection capture with a helper process (#183).

### Compatibility

The stricter queue validation above applies to queue files themselves, not to
how their directories are reached. A message, receipt, DLQ envelope, or wake
metadata file that is itself a symlink (or any non-regular file) is now
rejected; queue roots reached through symlinked parent directories — for
example a symlinked checkout or home layout — are unaffected. Files created by
the AMQ CLI are always regular files, so only hand-placed symlinks inside queue
directories are impacted.


## [0.39.0] - 2026-06-30
### Fixed

- `amq drain` and drain-mode `amq monitor` now claim inbox messages before
  parsing them, preventing duplicate consumption under concurrent drains.
- DLQ moves and retries now claim or update queue state before redelivery, and
  reject tampered original filenames before restoring messages.
- Multi-recipient delivery now preserves already committed inbox messages when
  a later recipient fails, and `amq send --project` now rejects multiple
  recipients instead of applying undefined cross-project partial semantics.
- AMQ-owned `--inject-via` wake processes started by `coop exec` or
  `wake repair` now exit when their recorded owner process is gone or no
  longer matches, preventing stale terminal injectors from blocking session
  reopen recovery.


## [0.38.0] - 2026-06-22
### Added

- `amq env --export` now prints eval-safe shell exports for opt-in terminal
  pinning, including `AM_BASE_ROOT` only when the resolved root is a session
  root (#149).

### Fixed

- `amq who`, `amq presence list`, and `amq doctor --ops` now present the
  reserved `user` mailbox as a human operator gate instead of a stale agent
  process (#139).
- The human operator handle `user` is now reserved for configured projects, and
  `amq coop init` seeds `claude,codex,user` by default so strict operator gates
  no longer require custom coop setup (#139).
- Release publishing now detects release commits inside normally merged release
  PRs while ordinary feature merge commits no-op before tag, artifact, or skill
  publishing jobs (#163).


## [0.37.1] - 2026-06-22

### Fixed

- Hardened general stale `.wake.lock` cleanup paths so `amq wake` acquisition
  and `doctor --ops --fix-wake-locks` refuse to remove locks whose live wake PID
  only appears stale because boot-id or process-start metadata was tampered or
  mismatched (#156).
- `amq send --root <path>` now shows the root basename as the session label for
  root-only local sends that are not routed by project, session, or
  from-session flags (#150).

## [0.37.0] - 2026-06-22
### Added

- Document operator-gate conventions in the `amq-cli` and `amq-spec` skills,
  covering structural human handoffs, initialized human handles, and spec
  approval gates (#136).
- Report and optionally fix identity-verified stale `.wake.lock` files from
  `amq doctor --ops`, including roots whose config is missing or corrupt (#151).
- Add `amq wake repair` plus `coop exec --wake-inject-via` support so managed
  launchers can restart a dead external-injector wake for a still-running agent
  session from a digest-bound, private saved target (#154).

### Fixed

- `amq coop exec --require-wake` can reuse an existing usable wake process, while
  still failing closed when the existing wake cannot safely inject (#153).


## [0.36.0] - 2026-06-13
### Changed

- `amq send` now refuses an explicit `--root` that targets a different base tree
  than the caller's active session (`AM_ROOT`/`AM_BASE_ROOT`) when no routing
  dimension (`--project`/`--session`/`--from-session`) is given. A direct `--root`
  is root selection, not federation routing: such a message carried no
  sender-origin metadata, so the recipient could not reply and a naive reply
  looped back into their own tree. Replyable cross-tree messaging must use
  `--project`/`--session`. Bare-root sends with no session env set are
  unaffected (#144).
- `amq send` no longer stamps `reply_to` on ordinary same-session sends; it is
  stamped only for actual cross-session/cross-project routes. The stray
  same-session `reply_to` is what made a direct cross-root send look replyable
  while looping into the replier's own tree (#144).


## [0.35.0] - 2026-06-13
### Added

- `amq send` and `amq reply` accept `--allow-empty` to deliver an intentionally
  blank body (for example when the subject carries the full message) (#143).

### Changed

- `amq send` and `amq reply` now treat `--body -` (and `--body @-` or an omitted
  `--body`) as stdin per the standard CLI convention, and **fail closed** when the
  resolved body is empty or whitespace-only instead of silently delivering a
  blank message. Previously `--body -` shipped a literal hyphen, so a dropped or
  mistyped body could reach the recipient blank with no warning. Pass
  `--allow-empty` to send a blank body deliberately (#143).
- Bumped the Go toolchain directive to 1.25.11 so CI and release checks pick up
  the standard-library fixes for GO-2026-5039 (`net/textproto`) and GO-2026-5037
  (`crypto/x509`) that `govulncheck` now flags.


## [0.34.1] - 2026-05-11
### Added

- `amq coop exec --require-wake` now refuses to launch the agent command unless
  the background wake process starts and confirms it acquired the wake lock,
  giving managed launchers a safe mode for wake health enforcement (#120).

### Changed

- Bumped the Go toolchain directive to 1.25.10 so CI and release checks use the
  standard-library vulnerability fixes required by `govulncheck`.


## [0.34.0] - 2026-04-28
### Added

- `amq wake` now supports an explicit external injection transport via `--inject-via <executable>`, repeatable `--inject-arg <arg>`, and bounded `--inject-timeout` (default `5s`), letting orchestrators and no-controlling-TTY environments receive wake notifications without TIOCSTI. AMQ appends the sanitized notification payload as the final argv element and does not run the command through a shell. `--bell` is honored on the inject-via path, and a one-time fallback warning is emitted before writing to stderr when the external injector fails (#99, closes #98).

### Fixed

- Release tooling preserves CHANGELOG compare links when preparing release PRs (#116).



## [0.33.0] - 2026-04-28
### Added

- `amq env --json` now emits the documented v1 machine-readable contract with `schema_version`, `amq_version`, `base_root`, `in_session`, `root_source`, always-present string fields, and `{}` for unconfigured `peers` (#101).
- Reserved extension metadata namespaces under `<AM_ROOT>/extensions/<layer>/` and `<AM_ROOT>/agents/<handle>/extensions/<layer>/`; `amq doctor --json` now reports passive root extension manifests and malformed extension metadata diagnostics without executing extension code (#102).
- `amq route explain --json` now reports canonical route resolution with routability, structured `argv`, display command, source/delivery roots, project, and session metadata for same-session, cross-session, and cross-project sends (#103).
- `amq send --from-session <source-session>` supports setup-terminal cross-session sends from a base root, writing the sender outbox in the source session and stamping `reply_to` for replies back to that session (#104).

### Fixed

- Explicit `--root`/`--from-root` project lookups no longer fall back to the current working directory's `.amqrc`, and global `~/.amqrc` no longer infers project identity from the home directory basename.
- `amq env --json` now emits `.amqrc` peer paths as resolved absolute paths so consumers do not need to reimplement AMQ's peer path resolution.
- Extension layer names now reject `..` substrings, and `amq doctor --json` only reads passive extension manifests that are regular files below the size cap.


## [0.32.2] - 2026-04-27
### Added

- `amq wake` now has an enabled-by-default, best-effort input-activity deferral gate before non-interrupt TIOCSTI injection. The gate only runs after a wake notification is pending, samples the controlling terminal for unread input and recent reads, and is bounded by `--input-poll-interval`, `--input-quiet-for`, and `--input-max-hold`. This does not prove the foreground app's prompt buffer is empty; a paused in-progress prompt can still be injected into and submitted. Atime sampling uses stdin when it is a TTY (the `/dev/tty` alias inode does not track underlying ttys reads on macOS, and a freshly opened `/dev/tty` fd is not always in the tty's open-file list on Linux); Linux tty atime is maintained at ~8s granularity, so `--input-quiet-for` values shorter than that are advisory.


## [0.32.1] - 2026-04-13
### Fixed

- `scripts/claude-session-start.sh` now rotates oversized `$HOOK_LOG` files opportunistically at hook start, keeping stderr logging bounded without affecting hook output or exit behavior.


## [0.32.0] - 2026-04-13
### Added

- `scripts/claude-session-start.sh` phase 2: SessionStart hook now re-injects coop context (session, project, peers, unread count) as `additionalContext` after `/clear` or context compaction, restoring the awareness Claude Code loses when its context is reset (#84, fixes #71). Composes existing CLI primitives — no new Go surface.
- Smoke test coverage for the SessionStart hook: phase 1 env-file write, phase 2 JSON shape, `/clear` recovery, quoted-root path round-trip, and `/clear` with env-file-only `AM_ME=<non-default>`.

### Fixed

- SessionStart hook is now safe under stock macOS `/bin/bash` 3.2 + `set -u`; replaced empty-array expansion (`"${ROOT_FLAGS[@]}"`) with explicit rooted/non-rooted command branches.
- SessionStart hook correctly round-trips POSIX single-quote-escaped roots (e.g. paths containing `'`); replaced fragile `sed` decoding with isolated `/bin/sh` eval of the matched `export` line.
- SessionStart hook `/clear` recovery now reloads `AM_ME` from the env file symmetrically to `AM_ROOT`, so phase 2 targets the correct handle when only the env file carries identity.


## [0.31.3] - 2026-04-12
### Changed

- Added token-efficiency guidance to the `amq-cli` skill: send file paths instead of inlining large file contents, and run multi-round AMQ review loops in background workers or subagents so intermediate rounds stay out of the main context.


## [0.31.2] - 2026-04-10
### Changed

- Doc sweep to align CLAUDE.md, README.md, skills, and CLI help text with the receipt ledger model — no more stale ack references in agent-facing or user-facing docs.
- Removed the unused `Header.AckRequired` field and `ack_required` JSON tag from the message format. Outgoing messages no longer carry the dead `"ack_required": false` field in their frontmatter.
- Dropped dead `--ack=false` branches from drain test helpers; simplified signatures to match the current drain API.


## [0.31.1] - 2026-04-10
### Changed

- `amq read` now applies the same strict header validator as `drain` and `monitor`, so messages with malformed headers are moved to DLQ and get a `dlq` receipt instead of staying in `inbox/new`.
- Simplified `receipt.WaitFor()` by collapsing the redundant `agent` parameter; callers now pass only the consumer that owns the receipt namespace.


## [0.31.0] - 2026-04-09
### Added

- Added delivery receipts with `drained` and `dlq` stages, plus the new `amq receipts list` and `amq receipts wait` commands for querying receipt history and waiting on receipt arrival.
- Added `amq send --wait-for <stage>` so senders can block for delivery confirmation on single-recipient handoffs.
- Added `receipt.WaitFor()` for targeted receipt polling by message id, consumer, and stage.

### Changed

- Replaced the old ack model with a receipt ledger stored under agent `receipts/` directories.
- Simplified receipt emission to consumer-local writes, with send-side waits reading from the actual delivery root instead of relying on mirrored receipt files.
- Bumped the Go toolchain to 1.25.9.

### Removed

- Removed the `amq ack` command, `--ack` flags, `ack_required` header field, and `acks/` directories from the active protocol and docs.

### Fixed

- Validated `header.ID` in `amq read` before emitting receipts, closing a path-manipulation risk on malformed message headers.

## [0.30.1] - 2026-04-05
### Added

- Regression tests for session name detection: 2 Go monitor tests (JSON session field) and 5 Python tests covering all resolution paths (`AM_BASE_ROOT`, `.amqrc`, `.agent-mail`, sibling sessions, non-session roots).
- Python session-name tests integrated into `smoke-test.sh` for CI coverage.


## [0.30.0] - 2026-04-05
### Added

- Notifications from `wake`, `monitor`, and hook scripts now include the session name (e.g., `AMQ [stream3]: message from codex - ...`) so agents can identify which session a message belongs to in multi-session setups.
- `monitor` JSON output includes a new `session` field when inside a session context.
- Python hook scripts (`codex-amq-notify.py`, `claude-amq-user-prompt-submit.py`) mirror the full Go `classifyRoot` logic including `AM_BASE_ROOT` and `.amqrc` resolution for session detection.


## [0.29.1] - 2026-04-05
### Fixed

- `amq send` and `amq reply` no longer silently drop positional arguments; they now return a usage error (exit 2) suggesting `--body`.


## [0.29.0] - 2026-04-04
### Fixed

- `--root` flag now overrides `AM_ROOT` when explicitly provided, fixing cross-session and cross-project sends from within active coop sessions.
- `classifyRoot()` no longer blindly trusts stale `AM_BASE_ROOT`; validates the supplied root is actually under the base before using it.
- Consolidated skill publishing into `release.yml` so it runs directly after the release job instead of relying on a tag-triggered workflow (tags pushed with `GITHUB_TOKEN` do not trigger other workflows).

### Changed

- `classifyRoot()` recognizes the default `.agent-mail` directory convention, enabling session detection in projects without `.amqrc`.
- Removed `guardRootOverride()` and dead `validate()` call sites across all command handlers (-140 lines).
- `send` and `reply` emit a `note:` to stderr when `--root` overrides `AM_ROOT` for visibility.
- `configuredBaseRoot()` now logs `.amqrc` parse/permission errors to stderr instead of swallowing them silently.

- SHA-pinned all remaining GitHub Actions across every workflow.
- Added concurrency groups and timeouts to all workflows.
- Scoped `release.yml` permissions per job instead of top-level `contents: write`.
- Reduced `publish-skill.yml` to a manual `workflow_dispatch` fallback (no longer triggered by tag push).
- Added `skip-skill-publish` dispatch input to `release.yml` for manual reruns.
- Updated `release.sh` PR body to reflect the consolidated release flow.


## [0.28.8] - 2026-04-02
### Fixed

- Passed the temp release-notes path directly to GoReleaser so GitHub Actions preserves the `--release-notes` argument during publishing.

### Fixed

- Wrote generated GitHub release notes to the runner temp directory so GoReleaser can publish without dirtying the checked-out tree.


## [0.28.7] - 2026-04-02
### Fixed

- Let release verification honor an explicit `VERSION` override so CI checks the tagged binary instead of a `git describe` snapshot.


## [0.28.6] - 2026-04-02
### Changed

- Switched releases to the shared PR-based `scripts/release.sh` flow, with `CHANGELOG.md` supplying the GitHub release notes and CI creating the version tag only after the merged release commit verifies.

### Fixed

- Removed deprecated release shims so there is exactly one supported release entrypoint.


## [0.28.5] - 2026-04-01

### Fixed

- Pinned the GitHub release workflow to the GoReleaser v2 series instead of floating `latest`, so upstream releases cannot silently change the AMQ release pipeline.
- Keyed manual release reruns to the requested tag in the workflow concurrency group, so rerunning an older release no longer shares the default-branch concurrency slot.

## [0.28.4] - 2026-04-01

### Fixed

- Treated `Version already exists` as success when a skill publish reruns after retrying without an alias, preventing false-negative publish failures after a successful publish without alias fallback.

## [0.28.3] - 2026-04-01

### Changed

- Aligned the shared release helper and GitHub workflows so manual tag reruns, metadata verification, marketplace notification, and skill publishing all follow the same release path.

## [0.28.2] - 2026-04-01

### Fixed

- Ad-hoc signed macOS release binaries with the stable identifier `io.github.avivsinai.amq` so Keychain approvals survive Homebrew upgrades.

### Changed

- Moved the release workflow onto `macos-latest` so signed darwin artifacts are produced in CI before Homebrew updates.

## [0.28.1] - 2026-04-01

### Fixed

- Avoided retrying skill publishes after an alias failure when the package version had already been uploaded successfully.
- Hardened release metadata validation so skill and plugin manifest versions must match the release tag before publishing.

### Changed

- Added a default-branch marketplace dispatch workflow so plugin updates are announced after merges to `main`.
- Documented the marketplace dispatch behavior and generalized release helper usage from fixed examples to `X.Y.Z`.

## [0.28.0] - 2026-03-30

### Added

- Tag-based skill publishing aligned with versioned releases.
- Tab-title statusline guidance in the AMQ skill documentation.

### Fixed

- Addressed release workflow issues around dispatch input handling, version validation, and variable name collisions.

## [0.27.0] - 2026-03-30

### Added

- `amq env --session-name` flag: prints current session name for statusline embedding (empty + exit 0 when not in a session)
- `session_name` field in `amq env --json` output
- Session-aware routing instructions in amq-cli skill: Claude now discovers sessions via `amq who --json` before cross-session sends
- Statusline snippet documentation in SKILL.md for showing AMQ session in Claude Code status bar
- Wake presence heartbeat: `amq wake` touches presence on startup and every 30s, so `amq who` reports agents as active while working

### Changed

- Moved `classifyRoot` from `send.go` to `common.go` (shared by send, reply, who, env)
- Added `resolveSessionName` helper combining `classifyRoot` + `sessionName`

## [0.26.0] - 2026-03-29

### Added

- Embedded the AMQ design philosophy in the project docs.

### Changed

- Added the main-branch documentation policy and removed frozen implementation
  specs from the docs tree.
- Aligned plugin manifests and metadata for the 0.26.0 release.

## [0.25.1] - 2026-03-28

### Changed

- Bumped the Codex plugin manifest version to 0.25.1.

## [0.25.0] - 2026-03-28

### Added

- Added cross-orchestrator integration surfaces for Symphony, Kanban, and
  `doctor --ops` (#47).
- Added Codex interface metadata to the plugin manifest.

### Fixed

- Corrected cross-project sender identity by preserving `from_project` (#48).

### Changed

- Renamed the spec skill to `amq-spec` to avoid naming collisions.
- Eliminated duplicated skill packaging.

## [0.24.1] - 2026-03-22

### Fixed

- `amq who` always showed agents as "stale" because presence was only updated by explicit `amq presence set` calls
- Presence `LastSeen` is now auto-updated (best-effort) on `send`, `drain`, and `reply`
- `presence.Touch` only creates a default record on missing file — corrupt presence files are no longer silently overwritten

### Added

- `presence.Touch(root, handle)` function for lightweight presence refresh

## [0.24.0] - 2026-03-19

### Added

- Cross-project messaging: send messages between agents in different projects on the same machine
- `.amqrc` extended with `project` (self-identity) and `peers` (name→path registry) fields
- `--project` flag for `amq send` to target a peer project's inbox
- Inline `agent@project:session` addressing syntax for terser cross-project sends
- `reply_project` header field for automatic cross-project reply routing
- `DeliverToExistingInbox`: atomic Maildir delivery that never creates directories in peer projects
- `findAmqrcForRoot`: root-aware `.amqrc` lookup (works when cwd differs from project dir)
- Decision threads protocol: decentralized cross-project decisions using existing AMQ primitives
- Skill docs: Cross-Project Routing and Decision Threads sections (v1.7.0)
- New reference doc: `references/cross-project.md`

### Changed

- `findAmqrcForRoot` prioritizes root-based lookup over cwd when root is provided
- Session detection uses `.amqrc` base root comparison as fallback when `classifyRoot` fails
- `--json` output omits misleading `source_session` when sender is at base root

## [0.23.0] - 2026-03-18

### Added

- Shell completions: `amq completion bash|zsh|fish` generates tab-completion scripts
- Routed help: `amq help <command> [subcommand]` dispatches to command-specific help
- Command registry: centralized command metadata drives help, routing, and completions

### Fixed

- `amq init` and `amq cleanup` now exit with code 2 (not 1) on missing required flags
- Flag parse errors (`amq send --bogus`) now exit with code 2
- Unknown command/subcommand errors include help hints consistently
- `amq completion --help` shows usage instead of erroring
- `amq env --help` no longer shows duplicate "Usage:" header

### Changed

- Top-level and subcommand group help auto-generated from registry (single source of truth)
- Presence help enriched to match dlq/swarm/coop format
- Empty "Options:" section suppressed when command has no flags

## [0.22.0] - 2026-03-18

### Added

- Cross-session messaging via `amq send --session <name>` with reply routing between sessions
- `amq who` command to list sessions and agents with active/stale presence status

### Changed

- Cross-session peer-to-peer threads are now session-qualified to avoid collisions
- `coop exec` now sets `AM_BASE_ROOT` for cross-session resolution

### Fixed

- Tightened cross-session validation around `reply_to`, session context detection, and foreign inbox checks

## [0.21.0] - 2026-03-11

### Added

- `amq swarm fail` and `amq swarm block` for richer task lifecycle tracking
- `amq swarm complete --evidence <json|@file>` for attaching structured proof-of-work

### Changed

- Swarm tasks now support `failed` and `blocked` statuses in listings and bridge events

### Fixed

- Reclaiming failed or blocked tasks now clears stale failure, block, and evidence metadata

## [0.20.0] - 2026-03-11

### Added

- `/amq-spec` slash command for the collaborative specification workflow

### Changed

- Moved the spec workflow out of the core CLI and into the `amq-spec` skill
- Replaced spec-specific core message kinds with generic kinds plus labels

### Fixed

- Tightened spec workflow follow-ups and corrected `NEXT STEP` phase guidance
- Enforced send-first-research-second and prevented partner implementation during spec review
- Bumped Go to 1.25.8 for `govulncheck` advisories `GO-2026-4602` and `GO-2026-4601`

## [0.19.0] - 2026-03-05

### Added

- `amq coop spec` collaborative specification workflow with guided `NEXT STEP` output

### Changed

- `coop exec` now defaults to `--session collab` when neither `--session` nor `--root` is provided
- Message-routing commands now require an explicit AMQ root context instead of inferring one implicitly

### Fixed

- Suppressed duplicate update checks in the `coop exec` wake subprocess
- Corrected `AM_ROOT` guidance in the AMQ skill for usage outside `coop exec`

## [0.18.0] - 2026-02-24

### Added

- `amq shell-setup` command: outputs shell aliases for quick co-op session management
- `--session` flag on `coop exec` and `env`: pure sugar for `--root <base>/<session>`

### Changed

- `--root` is now literal — no implicit session subdirectory appended
- `.amqrc` format simplified: `{"root": "..."}` (removed `default_session`)
- `coop init` no longer prompts for shell alias installation (use `eval "$(amq shell-setup)"` instead)

### Removed

- `--install` flag from `shell-setup` (use `eval "$(amq shell-setup)"` in your rc file)
- `default_session` field from `.amqrc` format
- Interactive prompts from `coop init`

## [0.17.1] - 2026-02-11

### Fixed

- Don't overwrite `.amqrc` when `--root` is explicitly provided in `coop exec`

## [0.17.0] - 2026-02-10

### Added

- `coop exec` command for running agents inside a cooperative session

### Removed

- `coop shell` and `coop start` commands (replaced by `coop exec`)

### Changed

- `.amqrc` is now written to `defaultRoot` instead of CWD

## [0.16.0] - 2026-02-08

### Added

- Agent Teams (swarm) integration with full codebase review fixes
- Homebrew tap auto-update via goreleaser

### Fixed

- CI release race condition with concurrency control
- CI: add `HOMEBREW_TAP_GITHUB_TOKEN` for goreleaser brew push

### Changed

- Bump `actions/setup-node` from 4 to 6
- Bump `actions/checkout` from 4 to 6

## [0.15.0] - 2026-02-04

### Added

- Initiator protocol and wake interrupts for agent coordination

## [0.14.1] - 2026-02-01

### Fixed

- Add `.amqrc` to `.gitignore` during `coop init`
- Skill publish workflow handles existing versions gracefully

### Changed

- Bump `golang.org/x/term` from 0.38.0 to 0.39.0
- Bump `actions/checkout` from 6.0.1 to 6.0.2
- Bump `actions/setup-go` from 6.1.0 to 6.2.0
- Bump `golang.org/x/sys` from 0.39.0 to 0.40.0

## [0.14.0] - 2026-01-28

### Changed

- `coop start` no longer execs agent; auto-starts wake instead

## [0.13.1] - 2026-01-26

### Fixed

- Auto-create `.gitignore` with `agent-mail` directory entry

[0.41.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.41.0...v0.41.1
[0.41.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.40.0...v0.41.0
[0.40.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.39.0...v0.40.0
[0.39.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.38.0...v0.39.0
[0.38.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.37.1...v0.38.0
[0.37.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.37.0...v0.37.1
[0.37.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.36.0...v0.37.0
[0.36.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.35.0...v0.36.0
[0.35.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.34.1...v0.35.0
[0.34.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.34.0...v0.34.1
[0.34.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.33.0...v0.34.0
[0.33.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.32.2...v0.33.0
[0.32.2]: https://github.com/avivsinai/agent-message-queue/compare/v0.32.1...v0.32.2
[0.32.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.32.0...v0.32.1
[0.32.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.31.3...v0.32.0
[0.31.3]: https://github.com/avivsinai/agent-message-queue/compare/v0.31.2...v0.31.3
[0.31.2]: https://github.com/avivsinai/agent-message-queue/compare/v0.31.1...v0.31.2
[0.31.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.31.0...v0.31.1
[0.31.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.30.1...v0.31.0
[0.30.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.30.0...v0.30.1
[0.30.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.29.1...v0.30.0
[0.29.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.29.0...v0.29.1
[0.29.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.8...v0.29.0
[0.28.8]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.7...v0.28.8
[0.28.7]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.6...v0.28.7
[0.28.6]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.5...v0.28.6
[0.28.5]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.4...v0.28.5
[0.28.4]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.3...v0.28.4
[0.28.3]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.2...v0.28.3
[0.28.2]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.1...v0.28.2
[0.28.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.28.0...v0.28.1
[0.28.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.27.0...v0.28.0
[0.27.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.26.0...v0.27.0
[0.26.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.25.1...v0.26.0
[0.25.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.25.0...v0.25.1
[0.25.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.24.1...v0.25.0
[0.24.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.24.0...v0.24.1
[0.24.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.23.0...v0.24.0
[0.23.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.22.0...v0.23.0
[0.22.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.21.0...v0.22.0
[0.21.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.20.0...v0.21.0
[0.20.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.19.0...v0.20.0
[0.19.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.18.0...v0.19.0
[0.18.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.17.1...v0.18.0
[0.17.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.17.0...v0.17.1
[0.17.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.16.0...v0.17.0
[0.16.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.15.0...v0.16.0
[0.15.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.14.1...v0.15.0
[0.14.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.14.0...v0.14.1
[0.14.0]: https://github.com/avivsinai/agent-message-queue/compare/v0.13.1...v0.14.0
[0.13.1]: https://github.com/avivsinai/agent-message-queue/compare/v0.13.0...v0.13.1
