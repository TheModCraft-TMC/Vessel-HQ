# Issue #314: Portainer release/2.45 sync

Target: Portainer `release/2.45` at `6b0f64bf2ad16de127da52e4aabd052ac91ef6a6`.
Merge base with Vessel `develop`: `4d3b5ceb9`. Range: 104 commits.

The merge into `develop` records the upstream tip as a parent, so GitHub counts
Vessel as 0 commits behind. The tree is the ported Vessel tree, not upstream's.

## Summary

| Area | Result |
|---|---|
| Backend (`backend-src`) | 46 ported, 8 already present, 10 present in adapted form, 2 present with newer dependencies, 4 version bumps skipped, 34 without backend changes |
| Root files | FIPS/SSRF lint rules and the Alpine CA bundle ported after review; upstream README, CONTRIBUTING, SECURITY and issue template changes skipped because Vessel keeps its own |
| Frontend (`web-src`) | 23 ported, 5 present, 5 obsolete, 1 deferred, 5 only changed generated API types (regenerated) |
| Versions | `RELEASE_VERSION` stays `1.3.5-beta.4`; API/datastore baseline stays `2.45.0` |

Rules used:

- Ported commits keep the upstream author and add an `Upstream:` line.
- Old Docker SDK calls were mapped to the `moby/moby` client Vessel uses, with
  request contexts where Vessel already passes them.
- Go dependencies were never downgraded. Vessel already pins newer Go,
  `x/crypto`, `x/net`, `x/mod` and gRPC versions.
- No Angular code was restored.

## Decisions

- **BE-13439 (`a86b6cc6d`)**: upstream lets a cancelled caller interrupt
  `compose down`. Vessel keeps teardown detached, because stack stop and delete
  run from request handlers and the Next.js API rewrite aborts after 30 seconds.
  The rest of the commit is ported. See `641ceb8db`.
- **Content security policy (`6b0f64bf2`)**: the Go API sends upstream's strict
  policy. The console keeps its nonce policy in `web-src/proxy.ts`, without the
  unused HubSpot, reCAPTCHA and Cloudflare Insights hosts.
- **Source connection tests (`d18649444`)**: the write-access check for changed
  settings also covers Vessel's Vault sources.
- **Source workflows (`08a5576af`)**: the environment access filter also covers
  Vessel's Vault secret-mapping stacks.
- **`8547ef53d`** was applied together with `24db2583e` in commit `3f7cd4738`, so
  that commit also carries the Helm namespace change.
- **Upstream tests not ported yet**: `ItemView.test.tsx` (`8a26eaf9d`),
  `TableActions.test.tsx` (`72a6e99d7`), `useContainer.test.ts` (`a99369494`) and
  `useCreateNamespaceMutation.test.ts` (`4f2af3973`). The behavior is ported or
  already present.
- **Realtime**: Vessel refetches active queries after every mutation, so the
  network delete fix also disables the item query while deleting.
- **Deferred `ff5a29ef3`**: the home stat card redesign needs a design decision,
  because Vessel styles these cards differently.

## Review round 1

Five reviewers (Claude Opus 5.5, Claude Fable 5.2, GPT-6.2 Astra, GPT-6.2 Sol,
Gemini 4 Neon) checked the branch. Fixed afterwards:

- Stack webhooks were visible on stack inspect and in GitOps workflow responses
  to users who may not manage the stack (Vessel lets them read stacks).
- Webhook redeploys ran with the request context, which ends with the 202 reply.
- Network details re-read a deleted network because of realtime invalidation.
- Console CSP gained `base-uri` and `form-action`; root lint rules and the Alpine
  CA bundle were ported.

Reported but not changed, because the code is the same as upstream
`release/2.45`: stored Git credential reuse when a stack's URL changes,
Kubernetes namespace and custom resource scope checks, Compose URL checks on
redeploy and start, per-file Compose validation, the Kubernetes proxy endpoint
type, the `nat` network exemption, stack start status order, Swarm file backup
removal and the optional `endpointId` contract. Older Vessel gaps found in the
review are tracked in #324.

## Checks (December 2, Darwin ARM64)

| Check | Result |
|---|---|
| `GOWORK=off go test -mod=readonly ./...` (backend) | exit 0; 160 packages passed |
| Swarm integration tests | Skipped; they need `INTEGRATION_TEST` and a Swarm host |
| `make generate-api` | exit 0 |
| Frontend guards, `pnpm typecheck`, `pnpm lint:ci` | exit 0 (lint: 0 errors, 198 warnings) |
| `pnpm test` | 404 files; 2669 passed, 5 skipped, 11 todo |
| `pnpm build` | exit 0 |

## Per-commit outcome

| Upstream | Subject | Backend | Frontend |
|---|---|---|---|
| `b746f737a` | fix(backup): remove blocking operations BE-12969 (#3509) | ported | none |
| `1c6a224e8` | fix(stacks): add more bind mount protections BE-13352 (#3511) | present (adapted) | none |
| `801ea9cff` | fix(access): port missing CE access code [r8s-1261] (#3517) | none | present (group Access tab exists: web-src/core/environment-management/environment-groups/ItemView/EditGroupView.tsx:67 (tabs/AccessTab.tsx); remove button isLoading at core/access-control/AccessManagement/AccessDatatable/AccessDatatable.tsx:76) |
| `084171907` | feat(rbac): Restrict secret data access to read only users [C9S-359] (#3514) | present | none |
| `de398c4a6` | fix(gitops): skip the source type selection step [BE-13379] (#3549) | none | obsolete (Vessel keeps the type-selection step because HashiCorp Vault is a second enabled source type (web-src/domains/gitops/sources/CreateView/steps/typeSelectOptions.tsx:58,86)) |
| `2459ef57e` | fix(login): handle same path RETURN_URL to avoid hung login [r8s-1273] (#3555) | none | ported |
| `056c40ec2` | fix(swarm): swarm network list [BE-13395] (#3568) | present (adapted) | none |
| `ba1c3c4d1` | fix(fips): disable Azure certificate auth in fips mode [BE-13373] (#3594) | present (lint rule) | none |
| `8d0a30212` | fix(fips): cleanup unused code in fips mode [BE-13375] (#3595) | present (adapted) | none |
| `ff5a29ef3` | feat(home): simplify environment list stat cards [C9S-417] (#3618) | none | deferred (visual redesign of home stat cards (feat); Vessel has its own environment card/stat styling (d4d36028f restored stats colors) and needs design sign-off plus browser check; includes tailwind 2xs font size) |
| `f7e0dfec5` | fix(ssrf): install SSRF-wrapped HTTP/HTTPS Git transports BE-13445 (#3644) | present | none |
| `9e92b876c` | fix(ssrf): match transports and clones by type instead of aliases in ruleguard rules BE-13445 (#3646) | ported (lint rules, 0060f9013) | none |
| `77bdc4159` | fix(helm): use SSRF transport to chart resolution BE-13445 (#3645) | present (adapted) | none |
| `a33c24873` | fix(edge-updater): fix broken status sort [BE-13450] (#3671) | none | ported |
| `20dfc5f33` | fix(registries): flush helm registry cache on credential change BE-13369 (#3669) | ported | none |
| `d87b1a49a` | fix(fips): secret-key-name flag help text [BE-13419] (#3626) | ported | none |
| `6f9f739ed` | fix(gitops): rename edit git settings button to edit stack settings [BE-13451] (#3653) | none | ported |
| `a50b4663e` | fix(kubernetes): erroneous pods listed on node details [R8S-1350] (#3698) | ported | ported |
| `2f5370c91` | fix(fips): add static checks for FIPS violations [BE-13374] (#3606) | ported (lint rules, 0060f9013) | none |
| `8d335eedd` | fix(security): bump x/mod, x/crypto, grpc and cel-go [DEV-156] (#3690) | present (newer deps) | none |
| `01e7810dc` | fix(gitops): note source polling interval doesn't apply to edge stacks [BE-13386] (#3705) | none | ported |
| `f217f5253` | fix(fips): helm verify chart linting (#3718) | present | none |
| `14b5a967f` | feat(bump): LTS patch version bump from 2.45.0 to 2.45.1 (#3717) | skipped: version bump | none |
| `a86b6cc6d` | fix(compose): propagate deployment context to stack undeploy [BE-13439] (#3715) | ported | none |
| `68535cc56` | docs(ce): refresh readme, security policy and contributing [DEV-152] (#3731) | none | none |
| `d51577c82` | feat(kubernetes): show node group, labels and taints on nodes [C9S-435] (#3726) | none | ported |
| `ca8c38e6c` | fix(edge): update pre-staging user guide link [DEV-116] (#3723) | none | ported |
| `0e32216e9` | fix(stacks): keep configs and secrets inside the stack dir BE-13497 (#3751) | present (adapted) | none |
| `04c4e1994` | fix(docker): fix dashboard volume count for restricted users [BE-13429] (#3764) | present (adapted) | none |
| `1baa4f46e` | fix(fips): make linting consistent [BE-13495] (#3745) | ported (lint rules, 0060f9013) | none |
| `09382f14a` | fix(security): close self-user/team escalation gap BE-13385 (#3844) | present (adapted) | none |
| `d11f66208` | fix(kubernetes): verify in-cluster API server TLS certificate BE-13488 (#3789) | present | none |
| `0a11e1018` | fix(gitops): tolerate and prevent orphaned workflow refs BE-13446 (#3851) | ported | none |
| `fed73393b` | fix(gitops): skip orphaned workflows when loading sources [BE-13346] … (#3852) | present (adapted) | none |
| `fc3f03418` | feat(addons): backport add-on on-behalf-of auth to 2.45 [R8S-1321] (#3859) | ported | none |
| `928224c3c` | fix(kubernetes): delete objects from the stack namespace when the manifest has no namespace BE-13545 (#3866) | present | none |
| `528b4d5d4` | fix(stacks): validate git auto-update and start redeploys BE-13396 (#3879) | ported | none |
| `295c250e9` | fix(kubernetes): defer proxy side effects to upstream success [C9S-487] (#3864) | present (adapted) | none |
| `4d30ae8f7` | fix(endpointgroups): prevent renaming the unassigned group [C9S-488] (#3886) | ported | ported |
| `645778856` | feat(bump): LTS patch version bump from 2.45.1 to 2.45.2 (#3909) | skipped: version bump | none |
| `0515df4f2` | fix(stacks): reject volumes_from in stack validator for non-admins BE-13397 (#3941) | present | none |
| `6ecaa0ba9` | fix(stacks): set artifact ref status after git redeploy BE-13577 (#3930) | present | none |
| `2d8475cc2` | fix(rbac): authorize agent docker and host routes [BE-13579] (#3961) | none | ported |
| `9442b597c` | docs(security): state the shared-responsibility scope and CE edition boundary [DEV-123] (#3916) | none | none |
| `f5a23342d` | fix(gitops): clone a shared source once per poll BE-13591 (#3969) | ported | none |
| `9ae609d57` | fix(auth): validate token scope on API requests [C9S-509] (#3911) | ported | none |
| `64acd71f2` | fix(kubernetes): fix node details gap and yaml tab crash [BE-13096] (#3986) | none | ported |
| `ccc0f6d99` | feat(bump): LTS patch version bump from 2.45.2 to 2.45.3 (#4008) | skipped: version bump | none |
| `f5ca99677` | fix(logs): apply username filter on authentication logs [BE-13608] (#4010) | none | obsolete (Angular auth-logs controller $evalAsync fix; Vessel has no authentication-logs view) |
| `e71d66321` | fix(deps): bump go to 1.26.10 and x/net to 0.60.0 [DEV-180] (#4015) | present (newer deps) | none |
| `e37372a74` | fix(images): use the portainer/base CA bundle in Alpine and kubectl-shell images [R8S-2086] (#4011) | ported (Alpine image, 1e16878b2) | none |
| `a2ec9d804` | fix(registry): hide AccessToken field on get [BE-13400] (2.45) (#4001) | present | none |
| `9fbcccdc5` | fix(gitops): honor webhook state and use edge webhook url on edit [BE-13531] (2.45) (#4002) | none | ported |
| `37f9c237e` | fix(users): load the users list for team leaders [C9S-531] (#4020) | none | ported |
| `af5193450` | fix(teams): stop a team leader removing or demoting themselves [C9S-533] (#4022) | ported | ported |
| `92f8ae952` | fix(users): keep at least one administrator [C9S-537] (#4025) | ported | ported |
| `1c571614f` | fix(users): show the create-user form to administrators only [C9S-532] (#4021) | none | ported |
| `d18649444` | fix(gitops): restrict stored git credentials to their own repository URL BE-13525 (#4029) | ported | API types regenerated |
| `a2a1e966e` | fix(gitops/workflows): open git settings from workflow edit [BE-13453] (#4048) | none | obsolete (CE side only prepares EditGitSettingsButton for the EE workflow-edit view; Vessel callers (domains/stacks/views/ItemView/StackInfoTab/StackActions.tsx:131, app/_components/platform/kubernetes/applications/DetailsView/ApplicationDetailsWidget/EditButtons.tsx:27) are inside env routes where URL env == stack.EndpointId) |
| `8a26eaf9d` | fix(docker): stop refetching a deleted network after delete [C9S-547] (#4078) | none | ported |
| `fd0f56862` | fix(helm): honor atomic on first install [BE-13621] (#4093) | ported | none |
| `cd7370066` | fix(docker): require network access to attach containers, services and builds to a network BE-13614 (#4109) | ported | none |
| `e44ff2991` | fix(tests): fix ce test failures (#4102) | ported | none |
| `24db2583e` | fix(fips): database restoring [BE-13410] (#3660) | ported | ported |
| `2d1ea9162` | chore(ce): update bug report versions and use branch-agnostic GitHub links [PLA-1083] (#4125) | ported | ported |
| `fc49ed488` | fix(stack): enforce namespace access on kubernetes stack inspect and file [C9S-504] (#4074) | ported | none |
| `8547ef53d` | fix(helm): only create the release namespace when missing [R8S-1372] (#4148) | ported (inside 3f7cd4738) | none |
| `7388ef72d` | chore(ce): point contributors at the default branch in CONTRIBUTING.md [PLA-1083] (#4135) | none | none |
| `a99369494` | fix(docker): skip the container query when there is no id [C9S-559] (#4143) | none | present (web-src/domains/containers/queries/useContainer.ts:34 (enabled !== false && !!containerId)) |
| `77ef46d11` | fix(edgestacks): key the edge stack list by its params [C9S-561] (#4147) | none | ported |
| `72a6e99d7` | fix(environments): show one toast when removing environments [C9S-562] (#4146) | none | ported |
| `d2336e954` | fix(stacks): reject cross-environment stack endpoint rebinding [BE-13628] (#4166) | ported | API types regenerated |
| `6c2319138` | fix(stacks): reject use_api_socket in stack validator for non-admins [BE-13630] (#4163) | ported | none |
| `66c22cf97` | fix(stacks): validate profiled services and reject include [BE-13651] (#4156) | ported | none |
| `b8cd2dec5` | fix(terminal): stop console shrinking to one line at fractional zoom [BE-12898] (#4196) | none | present (Vessel terminal uses bounded explicit heights, not content-derived h-full: web-src/core/realtime/Terminal/Terminal.tsx:178-183) |
| `605a98c68` | fix(edgestacks): reject helm dependencies outside the repo [BE-13650] (#4219) | ported | none |
| `52f82e7c7` | fix(websocket): enforce container access on attach and exec BE-13664 (#4200) | ported | API types regenerated |
| `264237276` | fix(gitops): redeploy inactive stacks from webhooks BE-13578 (#4211) | ported | none |
| `56971008f` | fix(endpointproxy): require authentication on the agent host proxy route BE-13653 (#4161) | ported | none |
| `e5c5f02b9` | fix(stacks): require the stack's own environment on start and stop BE-13659 (#4201) | ported | API types regenerated |
| `8250f092a` | fix(endpointproxy): require authentication on the agent host proxy route BE-13261 (#4209) | ported | none |
| `5da041857` | fix(workflows): read environment access check [BE-13611] (#4187) | ported | none |
| `3774374ec` | fix(swarm): force update service [BE-13572] (#4191) | ported | API types regenerated |
| `77f384872` | fix(docker): authorize the full resource id in proxied network, container, volume, config and secret routes BE-13657 (#4228) | ported | none |
| `c48fdb956` | fix(docker): authorize EndpointSettings.NetworkID on container create and network connect BE-13654 (#4230) | ported | none |
| `20e99c31a` | fix(helm): Switching helm release from git to manual [C9S-554] (#4226) | none | ported |
| `e2b8a845e` | chore(release): bump version to 2.45.4 (#4243) | skipped: version bump | none |
| `343947377` | Update bug report template for Portainer versions (#4255) | none | none |
| `08a5576af` | fix(sources): list source workflows env access check [BE-13652] (#4259) | ported | none |
| `9a48bba55` | fix(app): remove dead html5shim.googlecode.com script reference [BE-12742] (#4269) | none | obsolete (no app/index.html in Vessel; Next.js layout has no html5shim reference) |
| `d3728aacf` | fix(edgestacks): reject invalid Helm edge stack names [BE-13673] (#4248) | ported | none |
| `3513996f3` | fix(stacks): authorize the target environment on stack migration BE-13631 (#4298) | ported | ported |
| `70b8f7c00` | docs(server-ce): remove stale openamt flag example from contributing guide [DEV-221] (#4273) | none | none |
| `dbda06ccf` | fix(stacks): redact webhooks for users who can't update stacks [BE-13574] (#4242) | ported | none |
| `0586abe1f` | fix(customtemplates): git fetch Resource Access check [BE-13656] (#4258) | ported | obsolete (app/ change is a formatting-only test reflow; the test was written in final form in the 20e99c31a port) |
| `aa26f8b22` | fix(environment-groups): request group sizes on ce list [C9S-615] (#4305) | none | present (web-src/core/environment-management/environment-groups/ListView/EnvironmentGroupsTable/EnvironmentGroupsTable.tsx:20 (useGroups({ size: true }))) |
| `ab8e841ed` | fix(edge-update): reject schedules whose images aren't in the registry [R8S-2566] (#4303) | ported | none |
| `38342f636` | fix(stacks): ignore old swarm task failures in deploy status [BE-13469] (#4299) | ported | none |
| `5c642e251` | perf(kubernetes): optimize requests to edge environments BE-13740 (#4337) | ported | none |
| `52c3cefc4` | fix(kubernetes): send the user's token on agent stack deploys [C9S-705] (#4339) | ported | none |
| `bdba556d4` | fix(stacks): report swarm task failing before status check [BE-13707] (#4344) | ported | none |
| `4d75edd1e` | fix(customtemplates): concurrent git fetches [BE-13724] (#4331) | ported | none |
| `4f2af3973` | fix(kubernetes): wait for the default service account when granting a registry [R8S-2606] (#4352) | present | present (follow-up failures already reported after create: web-src/domains/namespaces/namespaces/queries/useCreateNamespaceMutation.ts:47-63; SA wait is backend (already ported)) |
| `6b0f64bf2` | feat(security): tighten content security policy [DEV-222] (#4342) | ported | ported |
