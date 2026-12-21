# Queue writes during a zap pause

A command takes admission for the queue family before its first portable write.
A process that serves a queue continuously holds a writer lease. A writer
without either gets `ZAP_UNADMITTED` from the storage guard on a registered
queue. The storage guard is active in each binary that registers `zapfence`:
`amq`, `amq-acp`, `amq-board`, `amq-bridge`, `amq-chatwatch`, `amq-keepalive`,
`amq-remote`, and `amq-zap`. An unregistered queue uses the shared registration
lock during writes so registration cannot publish a marker partway through a
guarded operation.

A closing gate refuses new work and waits for current owners to release
their admissions. `TestClosingGateDrainsExistingWriters` exercises the barrier.
`TestQueueReadsRemainAvailableDuringPause` checks list, who and thread list
against a byte snapshot.

## Storage

The paths below are relative to `internal/`. A pinned child or batch retains
the queue of its original delivery root. The test column names a gate regression
or a test of the underlying operation. A storage test alone does not exercise
every command that uses the operation.

| File | Guarded operation | Test |
| --- | --- | --- |
| fsq/layout.go | Create a queue or mailbox | TestWriterReleaseRemovesAdmission |
| fsq/create_directory_path_exclusive_unix.go | Create a session path | TestExclusiveSessionCreationChecksParent |
| fsq/delivery_root.go | Open or create a child, create exclusively, publish an initialized child | TestSlotAddWaitsForRegisterLock |
| fsq/delivery_root.go | Provision root directories, all mailbox leaves or one leaf through mkdirAllSynced | TestPausedQueueProtectsPinnedDescendants |
| fsq/delivery_root.go | Atomic and streaming replacement, exclusive and whole-file creation of portable state. Pause also blocks heartbeat writes to `bridge.liveness` and `progress.json`. | TestPausedQueueProtectsPinnedDescendants, TestCreateExclusiveFileRefusesReplacement |
| fsq/delivery_root.go | Ledger append, remove, create lock directories and DLQ sidecars | TestDLQPurgeRemovesEnvelopeLockFile |
| fsq/atomic.go | Create portable state directories before writing through a pinned root | TestWriteStateFileSyncsTheParentOfEachDirectoryItCreates |
| fsq/direct_child_remove.go | Rename without replacement and remove a staged directory | TestMailboxCleanupRespectsPause |
| fsq/maildir.go | Deliver to new or existing inboxes | TestQueueCommandsRespectPause, TestReplyAdmitsBothProjects |
| fsq/find.go | Claim mail from new into cur | TestMoveNewToCur |
| fsq/dlq.go | Quarantine and retry | TestMoveToDLQRecoversOneShotCommittedClaimSyncFailure, TestRetryFromDLQSerializesIndependentDeliveryRoots |
| notificationattempt/ledger.go | Provision a missing receipts directory before opening the host-local journal | TestPausedRawWritersLeaveMailboxAbsent |
| agentidentity/agentidentity.go, team/team.go | Publish via the pinned mailbox or team child | TestMailboxAttachRecordsTheHarness, TestPausedQueueProtectsPinnedDescendants |
| bridge/auth.go, bridge/xferv3/peer.go | Write identity, change trust and store or remove a peer | TestIdentityInitHonorsPause, TestPeerAddReplaceRollsTrustBackWhenStorePeerFails |
| bridge/xferv3/put.go | Create and publish an outgoing bundle | TestDiscardRemovesOwedAndRecordsFact |
| bridge/xferv3/ledger.go, recv.go, durable.go | Guard the receive transaction at withIDLock through staging, ledger append and rename | TestRecoverIntentWithStagePublishes |
| bridge/xferv3/round.go, tx.go | Guard the offer page through cursor updates, refusal notes and removal of delivered items | TestSettledItemLeavesNoRefusalOrBackoff |
| bridge/xferv3/up.go | Acknowledge an empty ledger, set backoff or discard under the receive lock | TestUpRefusesEmptyLedgerBesideMail, TestSetBackoffDoublesFromReasonedFile, TestPauseRefusesBridgeDiscard |

Path-only helpers such as `fsq.CreateNewFile` also serve non-queue files.
The queue caller supplies the guard before creating directories or temporary
files. Slot control files and registration markers use the registration protocol
itself. Home preferences, upgrade staging, launchd files, logs and caches are
outside portable mailbox state.

## Commands and companions

| Entry point | Admission scope | Test |
| --- | --- | --- |
| send, reply | Both roots through delivery, outbox and timers. Release before waiting for receipts. | TestReplyAdmitsBothProjects, TestProbeCrossProjectWaitHoldsTargetAdmission |
| handoff | Plan both legs, admit their roots, lock the sender and check for prior deliveries | TestHandoffAdmitsBeforeLock |
| thread settle --stale-resolved | Admit both roots of each independent board reply | TestThreadSettleStaleResolvedUsesBoardAuthority, TestThreadSettleStaleResolvedAcceptsPinnedChild |
| dispatch next, thread settle | Reuse the outer admission through all sends | TestDispatchNextKeepsAdmissionThroughClaim, TestPauseWaitsForThreeSettlements |
| drain, read, monitor | Admit each collection through claims, receipts and follow-ups. Monitor waits outside admission. | TestQueueCommandsRespectPause, TestRegisteredDrainPresence, TestMonitor_ExistingMessages |
| Approval state | Admit each actiongate transaction before the config lock for the pre-tool hook, board denial and external approval. A paused slot denies the action. | TestRegisteredSlotPrepare |
| Rules-change notices | Skip current versions. Admit before the seat lock, recheck the version and hold through the self-send and record update. | TestRegisteredRulesChangeOnce |
| wake | Admit mailbox creation before mkdir. Manual pause permits startup. Recovery blocks startup, Stop and wait hook doorbells, and new mail notifications until discharge. | TestStopIgnoresUndischargedMail, TestWakeRefusesUndischargedRecovery, TestWakeQueuePause, TestPausedWakeStartup |
| wake, coop hook | One follow-up promotion pass | TestProbeFollowUpPromotionWritesPausedRoot, TestQueueCommandsRespectPause |
| init, session create, coop init and exec | Selected family through provisioning. Exec releases before wake startup and takes new admission to publish identity. | TestQueueCommandsRespectPause, TestCoopExecAdmitsSelectedQueueThroughProvision |
| setup, doctor fix | Apply the selected queue changes | TestSetupWritesAuthoritativeAndPreferenceScopesThenNoOps, TestDoctorFixWakeLocksRemovesProjectStaleLocksAndKeepsUnverified |
| launch resume, launch seat replace and remove | Admit before reconciliation or backend changes. Release during the trust prompt and recheck on return. | TestLaunchResumeSessionRequiresExactGeneration, TestSeatChangesRefusePause |
| launch, session resume, launch close | Reconcile or close the selected session. Trust and rebind prompts release admission and recheck it on return. | TestLaunchCloseRefusesPausedSlot |
| cleanup | Recheck after confirmation before removal or journal changes | TestMailboxCleanupRespectsPause, TestCleanupIncompleteNativeExecution, TestCleanupLaunchJournalReportsExactTargetAndRequiresExplicitRoot |
| dlq retry and purge | Queue changes including envelope sidecars | TestDLQPurgeRemovesEnvelopeLockFile |
| instruction lifecycle | Publish owner evidence | TestInstructionLifecycleCLI |
| instruction configure | Admit the final resolved root before changing capture settings | TestQueueCommandsRespectPause |
| Claude native capture | Hold the remote-serve family writer lease through capture and housekeeping | TestWriterLeaseBlocksPause |
| amq-bridge identity, trust, peer, apply-file, put, enqueue, dial and discard | One local change, including trust rollback | TestIdentityInitHonorsPause, TestPauseRefusesBridgeDiscard, TestPeerPairPrintedNextStepRunsThroughDialSet |
| amq-remote up and attach | Provision and register, release before the supervisor loop. The host registry cleanup runs outside admission. Attach admits the selected mailbox. | TestUpReleasesAdmissionOnRegistryError, TestUpForgetsRegistrationDuringPause, TestMailboxAttachRecordsTheHarness |
| Remote events, mailbox prompts and routed replies | Admit every matching destination before the first event delivery. Admit the target before a claim. A transient route failure keeps the command pending. | TestEventsAdmitBatchBeforeDelivery, TestEventCursorCommitsOnlyAfterAdmittedMail, TestMailboxBindingDeliversAndEndsOnTheFinalReply, TestImportCrossProjectRepliesToCallerRoot |
| amq-board owner action | Admit the base for team record changes | TestPausedQueueProtectsPinnedDescendants |
| Bridge up, listen and sync, remote serve, ACP host and stdio, swarm bridge and chatwatch | Hold the family writer lease while serving. A conflicting pause returns WRITERS_ACTIVE. | TestStdioRefusesPausedQueue, TestWriterLeaseBlocksPause, TestWriterLeaseRefusesClosedGate, TestWriterReleaseRemovesAdmission |

## Host-local writes during pause

These files remain writable so the host can maintain wake and recovery state.
Creating a missing mailbox or receipts directory still requires admission.

| Files outside admission | Reason |
| --- | --- |
| Coop hook snapshots | host-local, not exported (Z3 skip class) |
| `agents/<handle>/presence.json` and `.presence.lock` | Creation and refresh of status, last seen, hook activity and notifier state stay local. Wake, drain, hooks and presence set can update the file. Send and reply refresh the sender’s presence after delivery. Monitor leaves it unchanged. Export skips both files. |
| Wake dialog, lock, owner and repair metadata | host-local, not exported (Z3 skip class) |
| Notification attempt ledger and rotations | host-local, not exported (Z3 skip class) |
| Lock files and zap metadata | host-local, not exported (Z3 skip class) |
| Remote link and credential state | host-local, not exported (Z3 skip class) |
