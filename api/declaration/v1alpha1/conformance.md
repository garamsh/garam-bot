# Declaration spec v1alpha1 conformance

The tests of `README.md`'s requirements: what each one is, and how a new implementation runs them.

## Running the suite

- **Admission suite**, `conformance/`: every case in `Cases()`, each a subtest named `<requirement>/<case>`. An implementation plugs in as a `conformance.Admitter`, which admits one object into a namespace and returns its spec as admitted, and runs `conformance.Run(t, admitter)`.
  - `TestFileForm` runs it against `manifest.Parse`.
  - `TestAPIServer` runs it against a Kubernetes API server serving `crds/`, by dry-run create under strict field validation. It needs `KUBEBUILDER_ASSETS`, which `make test` sets through setup-envtest. Without it, the test skips.
- **Schema and marker tests**, in this package and `manifest/`: what admission cannot reach, run by `go test` in the `api/` module.
- **Every admitted case** also asserts that the admitted object kept no status from the declaration (SCH-6), so an Admitter returns the whole object as admitted.
- **Reader suite**, `conformance/reader/`: the obligations of a program that reads the kinds and acts on them (SEC-2, TOOL-2, WS-1, VER-2, STA-1, STA-2). A reader plugs in through one interface for each group it meets, `SecretResolver`, `ToolCredentials`, `Attacher` and `StatusWriter`, as the fields of `reader.Readers`, and runs `reader.Run(t, readers)`; a group not plugged is skipped, named and not passing. The suite hands a reader its world as a plain `reader.World` (Secrets, Bots, the API server's audiences and the issuer), and a binding builds its own cluster or fakes from it. `reader.ReferenceReader` is the reference implementation, and `go test ./declaration/v1alpha1/conformance/reader/` from `api/` runs the suite against it, as part of `make test`. The cluster's manager is bound for `SecretResolver` and `StatusWriter` in garam-bot-operator's `internal/controller/conformance_test.go`, and no production reader is bound for `ToolCredentials` or `Attacher` (`docs/architecture/interfaces.md` §Open questions).

## Requirements and their tests

| Requirement | Tests |
|---|---|
| SCH-1 | `Run`: `SCH-1/*`, five kinds admitted. `TestCRDs_SCH1_DefineTheFourKindsNamespacedInOneGroupVersion` |
| SCH-2 | `Run`: `SCH-2/*` |
| SCH-3 | `Run`: `SCH-3/*`. `TestParse_SCH3_RefusesAnUnknownMetadataField` |
| SCH-4 | `Run`: `SCH-4/*`, metadata cases included. `TestRules_EveryRuleOfTheDefinitionsHasAnImplementation`, which holds the file form to every CEL rule of `crds/` |
| SCH-5 | `Run`: `SCH-5/placement defaults to Shared and access to Exclusive`. `TestParse_ReturnsTheTypedObjectWithDefaults` |
| SCH-6 | `Run`: `SCH-6/*`, and the status assertion on every admitted case |
| OWN-1 | `TestManagementOf_OWN1_AnObjectWithoutTheLabelIsTheClusters`, `TestManagementOf_OWN1_AnotherLabelValueIsRefused` |
| OWN-2 | `TestManagementOf_OWN2_AGaramOwnedObjectNamesItsDeclaration`, `TestManagementOf_OWN2_AGaramOwnedObjectWithAMalformedDeclarationIsRefused`, `TestMarkGaramOwned_*` |
| OWN-3 | `TestManagementOf_OWN3_AClusterOwnedObjectCarryingADeclarationIsRefused` |
| OWN-4 | `Run`: `OWN-4/a malformed ownership marker does not refuse the object`. The reader half: `ManagementOf` refuses a malformed marker (OWN-1 to OWN-3 above) |
| SEC-1 | `Run`: `SEC-1/*`. `TestParseSecretKeyRef_SEC1_*` |
| SEC-2 | `reader/SEC-2/*`, two cases: a reference resolves in the Bot's namespace, and to nothing where only another holds the Secret |
| WS-1 | `reader/WS-1/*`, three cases: the later Exclusive claim is not attached, by creation time and then name, and Exclusive and SharedRead claims do not share a Workspace while SharedRead claims do. Reporting the conflict on the Bot, which WS-1 only recommends, is not held |
| TOOL-1 | `Run`: `TOOL-1/*`. `TestRules_EveryRuleOfTheDefinitionsHasAnImplementation` |
| TOOL-2 | `reader/TOOL-2/*`, three cases: a credential reaches its server alone, a `secretRef`'s Secret that does not opt in holds the tool unavailable, and a federated tool of a place's own audience is held unavailable with no subject issued. That a credential is never written into a workspace is not held: the suite sees what a reader answers, not what it writes. The `garam` mode is not held. The cluster's manager is a reader: its copy of a `secretRef`'s value only where the Secret opts in is tested by the `Bot tools` spec `copies a Bot's tools into its tool Secret and catalog, a secretRef credential only where its Secret opts in` in garam-bot-operator's `internal/controller/bot_tools_test.go`, and the connector's refusal of a federated tool of the place's own audience by `TestWorkspace_AnswersTheToolsThePlaceHoldsAvailableAtTheProxysPathWithItsTrustAndAudience` in its `internal/workspaceaccess/tools_test.go`. Its refusal to mount a subject for a federated tool of the place's own audience is tested by the `Bot subjects` spec `gives the Pod a subject for each federated tool of an audience no service of the place's own accepts, and says once of each other` in `internal/controller/bot_subjects_test.go`. The tool proxy at a place, interface 8, is another reader |
| SVC-1 | `Run`: `SVC-1/*` |
| SVC-2 | None. The reader suite has no group for services yet: the reader is the bot's process, whose exchange and file are tested where garam-bot's side is built (ADR 0054) |
| VER-1 | `TestCRDs_VER1_EachNamesTheSpecRelease` |
| VER-2 | `reader/VER-2/*`, two cases: a reader attaches nothing for an access it does not know, and nothing for a lifetime it does not know. The other enums (`placement`, a condition's `status`) are not held |
| IMG-1 | `Run`: `IMG-1/*`. `TestCRDs_IMG1_NoPropertyNamesAnImage` |
| STA-1 | `reader/STA-1/*`: the Running condition is True while the process runs and False otherwise, with the condition's `observedGeneration` and the object's `status.observedGeneration` each the generation run (STA-1 names both). The runner that writes it is garam-bot-operator's Bot reconciler, from the runtime's status contract in `docs/architecture/runtime.md` |
| STA-2 | `reader/STA-2/*`: an Available condition a writer sets, which STA-2 makes optional, is one condition for the generation run, True with reason `Available` only while the process runs, and False with a reason STA-2 names otherwise. A writer that sets none passes. The suite holds the shape of the condition from the process's state, and not which reason a writer picks for a state it cannot see (`Starting`, `WaitingForGateway` and the rest need the runtime's own state). garam-bot's runtime tests that against its status file (`docs/architecture/runtime.md` §The status contract), and the operator's reconciler does not write the condition yet |
| FILE-1 | `TestParse_FILE1_AdmitsOneJSONDocument`, `TestParse_FILE1_RefusesAFileThatIsNotOneDocument` |
