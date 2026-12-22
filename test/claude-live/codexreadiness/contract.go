package codexreadiness

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

const v43ProfileID = "codex-readiness-fallback-20s-v43"
const currentProfileID = v43ProfileID
const retainedV42ProfileID = "codex-readiness-fallback-20s-v42"
const retainedV41ProfileID = "codex-readiness-fallback-20s-v41"
const retainedV40ProfileID = "codex-0166-fallback-20s-v40"
const retainedV39ProfileID = "codex-0166-fallback-20s-v39"
const retainedV38ProfileID = "codex-0166-fallback-20s-v38"
const retainedV37ProfileID = "codex-0166-fallback-20s-v37"
const retainedV36ProfileID = "codex-0166-fallback-20s-v36"
const retainedV35ProfileID = "codex-0166-fallback-20s-v35"
const retainedV34ProfileID = "codex-0166-fallback-20s-v34"
const retainedV33ProfileID = "codex-0166-fallback-20s-v33"
const retainedV32ProfileID = "codex-0166-fallback-20s-v32"
const retainedV31ProfileID = "codex-0166-fallback-20s-v31"
const retainedV30ProfileID = "codex-0166-fallback-20s-v30"
const retainedV29ProfileID = "codex-0166-fallback-20s-v29"
const retainedV28ProfileID = "codex-0166-fallback-20s-v28"
const retainedV27ProfileID = "codex-0166-fallback-20s-v27"
const retainedV26ProfileID = "codex-0166-fallback-20s-v26"
const retainedV25ProfileID = "codex-0166-fallback-20s-v25"
const retainedV24ProfileID = "codex-0166-fallback-20s-v24"
const retainedV23ProfileID = "codex-0166-fallback-20s-v23"
const retainedV22ProfileID = "codex-0166-fallback-20s-v22"
const retainedV21ProfileID = "codex-0166-fallback-20s-v21"
const retainedV20ProfileID = "codex-0166-fallback-20s-v20"
const retainedV19ProfileID = "codex-0166-fallback-20s-v19"
const retainedV18ProfileID = "codex-0166-fallback-20s-v18"
const retainedV17ProfileID = "codex-0166-fallback-20s-v17"
const retainedV16ProfileID = "codex-0166-fallback-20s-v16"
const retainedV15ProfileID = "codex-0166-fallback-20s-v15"
const retainedV14ProfileID = "codex-0166-fallback-20s-v14"
const retainedV13ProfileID = "codex-0166-fallback-20s-v13"
const retainedV12ProfileID = "codex-0166-fallback-20s-v12"
const retainedV11ProfileID = "codex-0166-fallback-20s-v11"
const retainedV10ProfileID = "codex-0166-fallback-20s-v10"
const retainedV9ProfileID = "codex-0166-fallback-20s-v9"
const retainedV8ProfileID = "codex-0166-fallback-20s-v8"
const retainedV7ProfileID = "codex-0166-fallback-20s-v7"
const retainedV6ProfileID = "codex-0166-fallback-20s-v6"
const retainedV5ProfileID = "codex-0166-fallback-20s-v5"
const retainedV4ProfileID = "codex-0166-fallback-20s-v4"
const retainedV3ProfileID = "codex-0166-fallback-20s-v3"
const retainedV2ProfileID = "codex-0166-fallback-20s-v2"
const retainedProfileID = "codex-0166-fallback-20s-v1"

// Offline interpretation belongs to the recorded profile, independently of
// which profile new campaigns use. Add future profiles explicitly after review.
type profileCapabilities struct {
	providerVersionIndependent bool
	versionExclusionPhase      bool
}

func (p Profile) capabilities() profileCapabilities {
	switch p.ID {
	case retainedV41ProfileID, retainedV42ProfileID, v43ProfileID:
		return profileCapabilities{providerVersionIndependent: true}
	default:
		return profileCapabilities{versionExclusionPhase: true}
	}
}

// v43 combines Resume From's shared lifecycle, startup and refusal contracts
// with main's v42 Codex draft-clear qualification. The v37 selector,
// 20-second budget, ResultMatches and five source inputs remain unchanged.
// Codex Targets remain unsupported for Resume From. Retain v42 and earlier.
// Re-pinned in place for b.nnp's Account Folder rule (Transcript recovery
// item 3 and the ErrResumeFromMismatch row) merged with PM-01's empty Source
// transcript refusal (t1.urd.ya), again for its final form (a row with no
// recorded launch home resolves under the resuming HOME, t3.urd.e4.ej.uk), and
// for its saved-HOME qualification (a saved HOME leaves a row's folder unknown
// only when the row has no selector, t3.urd.iq.34.nt): no readiness case reads
// them.
var callerContractPin = reviewedContractPin("03beb4dded7fa5436f7548128a0478837660761f6517750f2228aca5f8f38e59")

// Keep main 424e6d52's exact v42 section profile (b.erq) for evidence only.
// Its selector/classification remains callerContractSectionsV37.
var retainedV42CallerContractPin = reviewedContractPin("cff77d287c67889f4875a09270f0385fad484a9c5fc2b4a59b1276f4ee642665")

// Keep main 60a1df54's exact v41 section profile for evidence only.
// Its selector/classification remains callerContractSectionsV37.
var retainedV41CallerContractPin = reviewedContractPin("cb3bf58f14a1f6335ad8270cefbfe93681ba8f97631f595e126644e4a909b4e3")

// Keep main e400ec90's exact v40 section profile (b.erq) for evidence only.
// Its selector/classification remains callerContractSectionsV37.
var retainedV40CallerContractPin = reviewedContractPin("04824a411a81deda884ea96c5dc25de2b81da5cff246837b28b96a7f8b49375d")

// Keep main fe283988's exact v39 section profile (b.n2z) for evidence only.
// Its selector/classification remains callerContractSectionsV37.
var retainedV39CallerContractPin = reviewedContractPin("9ec44f0053b307c824711300c53320481ba9a7a48c2006c67d1fa48ac24de625")

// Keep main a25e0f77's exact v38 section profile (b.syg) for evidence only.
// Its selector/classification remains callerContractSectionsV37.
var retainedV38CallerContractPin = reviewedContractPin("2d1325a071ff5c619a16ddd0285695a60d3d67886c41674311dc347384678c81")

// Keep main cbb71a6e's exact v37 section profile (b.rzi) for evidence only.
// Its selector/classification remains callerContractSectionsV37.
var retainedV37CallerContractPin = reviewedContractPin("b69b160198f918d8a29bc1014524f7d1e2ce4dccd0469c34b551ee5438667c3e")

// Source inputs remain pinned whole, separately from the document section pin.
var contractInputs = map[string]string{
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// V42's source inputs remain pinned whole, independently of future setup.
var retainedV42ContractInputs = map[string]string{
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// V41's source inputs remain pinned whole, independently of future setup.
var retainedV41ContractInputs = map[string]string{
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// V40's source inputs remain pinned whole, independently of future setup.
var retainedV40ContractInputs = map[string]string{
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// V39's source inputs remain pinned whole, independently of future setup.
var retainedV39ContractInputs = map[string]string{
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// V38's source inputs remain pinned whole, independently of future setup.
var retainedV38ContractInputs = map[string]string{
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// V37's source inputs remain pinned whole, independently of future setup.
var retainedV37ContractInputs = map[string]string{
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep the reviewed v36 whole-file profile (b.gop) for evidence loading only.
var retainedV36ContractInputs = map[string]string{
	"docs/caller-contract.md":               "ff502fbd64162eb3a6c8c847530bfca3c3c3b7e70c264e5a54ae15e2a3e9acb9",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 185e1317's exact v35 map (b.yxj), never for new setup.
// Setup uses only this reviewed profile. A changed input stops setup;
// updating a hash requires re-reading its contract.
// b.yxj raises the TypeScript client's default timeout to 60 seconds.
// Re-read the merged caller contract, including b.rdy's guarded resume and
// b.5td's owner-qualified permission row holds, and the legacy-submission
// comment. Codex send behavior, the 20-second pending budget and ResultMatches
// are unchanged. New setup uses v35; keep exact v34 through v1 maps for
// evidence loading only.
var retainedV35ContractInputs = map[string]string{
	"docs/caller-contract.md":               "77a6d97ef31ad1edce4f4c660d793a509b98f49a5867705a1a081071efd8249b",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "3aab97f33d3a47f7db983e0a557ee8a431bd86245805688872b7369d5eecbbe4",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 4c3ee1c9's exact v34 map (b.rdy), never for new setup.
// Its caller contract documents guarded resume refusal.
var retainedV34ContractInputs = map[string]string{
	"docs/caller-contract.md":               "533d115a2101e971fec18635593b46b2359b0e2746e31ad169ae9e85ee5721c8",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 2f35716c's exact v33 map (b.5td), never for new setup.
// Its caller contract documents owner-qualified permission row holds.
var retainedV33ContractInputs = map[string]string{
	"docs/caller-contract.md":               "275ddda75d7e6473642f3daa38e41810d215e05b7305878237626165d8a46134",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main ec34579f's exact v32 map (b.4im), never for new setup.
// Its caller contract documents typed Claude shell/slash commands, state
// and queueing.
var retainedV32ContractInputs = map[string]string{
	"docs/caller-contract.md":               "982267d7a9063bf118fab944c36415ba7e417765fe1c8a7f31a3131bfa6c7c7e",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 87e89242's exact v31 map (b.3oe), never for new setup.
// Its caller contract documents resume reopening a session another live row records.
var retainedV31ContractInputs = map[string]string{
	"docs/caller-contract.md":               "3dfc81275894b455f558749fbfa838840394d981ba2627994a485dc4567c2778",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 3b44581e's exact v30 map (b.kg7), never for new setup.
// Its caller contract describes finding the next Cursor permission request
// while the row stays check_permission.
var retainedV30ContractInputs = map[string]string{
	"docs/caller-contract.md":               "4434fe3678a95818b452c19dfb21417844af24289ec132fe59941fdf8930d1c0",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main e4cbd92d's exact v29 map (b.tdz), never for new setup.
// Its caller contract lets resume, reuse, covered delete and verified pause
// proceed once every earlier helper's lease proves it gone.
var retainedV29ContractInputs = map[string]string{
	"docs/caller-contract.md":               "1a0ec4927dcc9c74a55a50f09b0548fc4de5e34c8c3fc0102f2ab084f1fb8656",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 564a30e6's exact v28 map (b.sh3), never for new setup.
// Its caller contract documents the after-turn-end fallback for abandoned
// Codex requests.
var retainedV28ContractInputs = map[string]string{
	"docs/caller-contract.md":               "115ee47a5c7579918d64aa330e87645c5e86fcaafa815fa971c7a6374e69df0c",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 0091d96f's exact v27 map (b.fcp), never for new setup.
// Its caller contract adds a human handoff for a dead recorded pid namespace.
var retainedV27ContractInputs = map[string]string{
	"docs/caller-contract.md":               "46558f68d7190df2b37b1f26e22f700b9576da2dfcfba7f7d26a1f978d9dd59a",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 545455a1's exact v26 map (b.e19), never for new setup.
// Its caller contract documents abandoned Codex permission requests and
// recovery; send behavior and the five source inputs are unchanged in v27.
var retainedV26ContractInputs = map[string]string{
	"docs/caller-contract.md":               "36e125e62e53c28b55a41164f18ee1287005773c76f5cddc7450d463de23a159",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main bb9ea580's exact v25 map (b.ajo), never for new setup.
// b.ajo clarifies Claude's permanently unsighted wake and Launch End recovery.
// Re-read the caller contract: send behavior, the 20-second budget and
// ResultMatches are unchanged. b.a44 (main 6dcf1ab3) changed only doc
// comments in pkg/api/sendkeys.go, so v25 records its new hash; the other
// four source inputs are unchanged. New setup uses v25; keep exact v24
// through v1 maps for evidence loading only.
var retainedV25ContractInputs = map[string]string{
	"docs/caller-contract.md":               "050bfd02e47548897238134185fda347027ca05ae024e70f9559f1aebb0179c1",
	"pkg/api/sendkeys.go":                   "ef3e0bd10ebae1f049bd8f8347df47ea7bf3b88273b09533a8ab4890514fe2d4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 69042e25's exact v24 map (b.maz), never for new setup.
// b.maz, merged after b.n9u (main 522fb717): the caller contract documents
// verb-time HOME refusals as ErrStoreOpen/no_home, with their early/late row
// consequences. Send behavior, the 20-second budget, ResultMatches and the
// five source inputs are unchanged. New setup uses v24; keep exact v23
// through v1 maps for evidence loading only. b.maz's branch-only v22 and
// v23 recorded no evidence.
var retainedV24ContractInputs = map[string]string{
	"docs/caller-contract.md":               "05041cf24bd9fc0e2113ec74519ad981fc95e6aaf97e5d34242eab78f8cc10b7",
	"pkg/api/sendkeys.go":                   "24384ecbdcabb0e3afc494cfb0d83a2f4d8bcbb465d37f08ac64950237cf18e4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main 522fb717's exact v23 map (b.n9u), never for new setup.
// b.n9u, merged after b.jf1 (main c49c1684): Linux Claude fallback text over
// 512 bytes through 32 KiB is paced. Re-read the caller contract and
// sendkeys.go GoDoc: Codex behavior, including b.jf1's ordinary waiting
// observation, its 20-second pending budget and ResultMatches are unchanged.
// The legacy observation comment points to Claude's timeout headroom;
// sendkeys_trail.go, input_admission.go and codex_turn.go are unchanged.
// New setup uses v23; keep exact v22 through v1 maps for evidence loading
// only. b.n9u's branch-only v22 recorded no evidence.
var retainedV23ContractInputs = map[string]string{
	"docs/caller-contract.md":               "f7181d5c5eacc44f870e1431719f2a79eb3ba57a002e596d923c42662b464005",
	"pkg/api/sendkeys.go":                   "24384ecbdcabb0e3afc494cfb0d83a2f4d8bcbb465d37f08ac64950237cf18e4",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "2de8c62c91332a29d6af36b120b3e57556ea6eb980bab5e628d975bae5f1e968",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main c49c1684's exact v22 map (b.jf1), never for new setup.
// b.jf1 extends ordinary waiting Codex fallback to the same 20-second
// observation as pending input, accepting a counted fast start/Stop or live
// state from an older hook. sendkeys.go, sendkeys_legacy_submission.go and
// the caller contract change. The trail and admission inputs are unchanged.
// Add codex_turn.go: its counter writer is
// now part of fast-turn proof. New setup used v22; v21 through v1 remain
// unchanged for evidence loading only.
var retainedV22ContractInputs = map[string]string{
	"docs/caller-contract.md":               "c2c69c2e66034fe1d59f0b035b453f60795d4d9d712303a3e94bb3df8a3a5b58",
	"pkg/api/sendkeys.go":                   "82ba4cd54aedd57924e5dcf71fe638f513495c5c032f5b983808a5fc5f7a8d26",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "1f791f69e8d80a65daca9faf0fb2a4f581d8bf715726f062b728b846d96b680c",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
	"internal/store/codex_turn.go":          "8637dbda99f7a5455f8e1548d99b584168ae30ddceaf9fafc81cebac12f6a672",
}

// Keep main a32d05a8's exact v21 map, never for new setup.
// b.sk9, merged after b.edd (main ca1f4850): Claude literal text+Enter is
// CSI-u, and pause's /exit follows b.edd's C-c clear with that Enter. Re-read
// the caller contract and sendkeys.go GoDoc: Codex behavior, its 20-second
// pending budget and ResultMatches are unchanged; the other three inputs are
// unchanged. New setup uses v21; main's v20 and v19 through v1 remain for
// evidence loading only. b.sk9's branch-only v20 recorded no evidence.
var retainedV21ContractInputs = map[string]string{
	"docs/caller-contract.md":               "afd0202283e6ec318cfcb9bdf51de00b58c000d8da2c814cb3184cfb9f076718",
	"pkg/api/sendkeys.go":                   "bb89f06a42ee9ad22a8f0b2cb98590bc389f89e98e90f6828da04332512ed181",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// Keep main ca1f4850's exact v20 (b.edd), never for new setup.
var retainedV20ContractInputs = map[string]string{
	"docs/caller-contract.md":               "c411b0005cc87201bcd62b8faa7f270bba11593f0777b44e07b8ebae84a9f177",
	"pkg/api/sendkeys.go":                   "4176a1bb09552a9c2402b63304681ca9242deba3ee19c180a124dc249d3c20cf",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// Keep main's exact v19 map for evidence loading, never for new setup.
var retainedV19ContractInputs = map[string]string{
	"docs/caller-contract.md":               "ed50499410f593711179f296f5910f93a03d2be0bf5f4ff3b4bcbec023ada2b9",
	"pkg/api/sendkeys.go":                   "4176a1bb09552a9c2402b63304681ca9242deba3ee19c180a124dc249d3c20cf",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// Keep main e7dca599's exact v18 (b.fm1), never for new setup.
var retainedV18ContractInputs = map[string]string{
	"docs/caller-contract.md":               "15350ffb6f27bb315c26364d91b2ce1e8ca95f50dc343da0c7d87e86cac0974a",
	"pkg/api/sendkeys.go":                   "4176a1bb09552a9c2402b63304681ca9242deba3ee19c180a124dc249d3c20cf",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// Keep b.tnw's exact v17 map for evidence loading, never for new setup.
// b.fm1's hook payload bounds changed only the caller-contract input; all four
// send/admission files and ResultMatches stayed unchanged.
var retainedV17ContractInputs = map[string]string{
	"docs/caller-contract.md":               "1c1507db01e0c4bf3b9e75344176ac0f4dec141add06c67bbdab14157d0e0f93",
	"pkg/api/sendkeys.go":                   "4176a1bb09552a9c2402b63304681ca9242deba3ee19c180a124dc249d3c20cf",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// Keep b.ts6's exact v16 map for evidence loading, never for new setup.
// b.tnw's Template-read error text changed only the caller-contract input; all
// four send/admission files and ResultMatches stayed unchanged.
var retainedV16ContractInputs = map[string]string{
	"docs/caller-contract.md":               "707baa68afe72e72605e1f5c1b78386a90c881a8c65bb0bc95528869d8a8f373",
	"pkg/api/sendkeys.go":                   "4176a1bb09552a9c2402b63304681ca9242deba3ee19c180a124dc249d3c20cf",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// Keep b.jdg's exact v15 map for evidence loading, never for new setup.
// b.jdg's list --state text changed only the caller-contract input; all four
// send/admission files and ResultMatches stayed unchanged.
var retainedV15ContractInputs = map[string]string{
	"docs/caller-contract.md":               "2004ea2b669156cb1995db87fcf42c9840240819281378877a5dfb7a968f77ee",
	"pkg/api/sendkeys.go":                   "e2556dafbb9fbfbc6bf775c02fdb9dc119ae0def82e767eacc55de04d3258c80",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// Keep b.ar9's exact v14 map for evidence loading, never for new setup.
// Re-read the merged caller contract for b.ar9 on top of b.hb2: only Claude
// startup/resume hand-over, wrapper and wake-timing descriptions change.
// Codex send results, SR-4.1, SR-4.2, D7 and ResultMatches remain unchanged.
var retainedV14ContractInputs = map[string]string{
	"docs/caller-contract.md":               "77d5dea0f29b8c60c219e01549853b386c00e5280338a7bd58c32a611d87e054",
	"pkg/api/sendkeys.go":                   "e2556dafbb9fbfbc6bf775c02fdb9dc119ae0def82e767eacc55de04d3258c80",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// Keep main's b.hb2 v13 exact hashes for evidence loading, never for new setup.
// b.ar9's unmerged v13 reused that ID but never landed on main; drop that profile.
var retainedV13ContractInputs = map[string]string{
	"docs/caller-contract.md":               "8d8902226bf4c82952e8fffa392bb4df1380eed2677a194dfa21d4e720c5f232",
	"pkg/api/sendkeys.go":                   "e2556dafbb9fbfbc6bf775c02fdb9dc119ae0def82e767eacc55de04d3258c80",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// b.hb2 changes only the caller-contract input; the four pinned send/admission
// files and ResultMatches stay unchanged. Keep v12's exact hashes (b.ek4)
// for evidence loading, never for new setup.
var retainedV12ContractInputs = map[string]string{
	"docs/caller-contract.md":               "43e50f7af652b3c3d2e187e499d1cd35687a139a779d76235b52da85625b6c36",
	"pkg/api/sendkeys.go":                   "e2556dafbb9fbfbc6bf775c02fdb9dc119ae0def82e767eacc55de04d3258c80",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "16d566fbd93defea1fe6342fa2800ad80ee70f43e4546808bb8bcb0e084cd8f7",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// b.ek4 changes only Claude's submission window/advice and the caller-contract;
// Codex send results and ResultMatches stay unchanged. Keep v11's exact
// hashes (b.fd9) for evidence loading, never for new setup.
var retainedV11ContractInputs = map[string]string{
	"docs/caller-contract.md":               "8820a71a9782ba1c36af19eef58dbd00a2dcb70f844d78e3d7fbc476305d0c06",
	"pkg/api/sendkeys.go":                   "e2556dafbb9fbfbc6bf775c02fdb9dc119ae0def82e767eacc55de04d3258c80",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// b.fd9's collection-read text changes only the caller-contract input; all
// four send/admission files and ResultMatches stay unchanged. Keep v10's
// exact hashes (b.rho) for evidence loading, never for new setup.
var retainedV10ContractInputs = map[string]string{
	"docs/caller-contract.md":               "93181aad16e2d135d4a21b1a760e6ca18fb03191c822792dd38e7664f6d53965",
	"pkg/api/sendkeys.go":                   "e2556dafbb9fbfbc6bf775c02fdb9dc119ae0def82e767eacc55de04d3258c80",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "1d8057d3075c8f18f88a6d19b190ef6290cda4c75614e87a64d718a59a5e59db",
}

// b.rho adds the opt-in row guard on top of b.uc7's Claude wake changes.
// Unguarded Codex send/readiness behavior and ResultMatches stay unchanged.
// Keep v9's exact hashes (b.uc7) for evidence loading, never for new setup.
var retainedV9ContractInputs = map[string]string{
	"docs/caller-contract.md":               "8cfc631b7b8c42dcabd0bd176624a034705c8ca44ac56350c49e37ea48e700f3",
	"pkg/api/sendkeys.go":                   "65aea33f988ecda9398dc50fffb50a126e1c39835aade1489ddd8cbc0e9b317d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// The b.uc7 merge changes only the caller-contract input; all four
// send/admission files and ResultMatches stay unchanged. Keep v8's exact
// hashes (b.n81) for evidence loading, never for new setup.
var retainedV8ContractInputs = map[string]string{
	"docs/caller-contract.md":               "4a078e9db6a23a359783bd2f7354ec1d7312d5d3e04e8ef155e5a03fc7c77ce8",
	"pkg/api/sendkeys.go":                   "65aea33f988ecda9398dc50fffb50a126e1c39835aade1489ddd8cbc0e9b317d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// HOME handling changes only the caller-contract input; all four
// send/admission files and ResultMatches stay unchanged. Keep v7's exact
// hashes for evidence loading, never for new setup.
var retainedV7ContractInputs = map[string]string{
	"docs/caller-contract.md":               "c45ed2f3b4d5a662f8818a2103fe13f681fa0c5fadb10727e2451460dc150dcc",
	"pkg/api/sendkeys.go":                   "65aea33f988ecda9398dc50fffb50a126e1c39835aade1489ddd8cbc0e9b317d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// The b.3in merge changes only the caller-contract input; all four
// send/admission files and ResultMatches stay unchanged. Keep v6's exact
// hashes for evidence loading, never for new setup.
var retainedV6ContractInputs = map[string]string{
	"docs/caller-contract.md":               "a9695d0dbe5e43df0498608ccc492601881e81f4da5f22e33355968fb3bc70ad",
	"pkg/api/sendkeys.go":                   "65aea33f988ecda9398dc50fffb50a126e1c39835aade1489ddd8cbc0e9b317d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// The b.qzj merge changes only the caller-contract input; all four
// send/admission files and ResultMatches stay unchanged. Keep v5's exact
// hashes for evidence loading, never for new setup.
var retainedV5ContractInputs = map[string]string{
	"docs/caller-contract.md":               "64c6a189815243392143d95c5f9776a4689b7cdfaa5981a6095bd72748e689e9",
	"pkg/api/sendkeys.go":                   "65aea33f988ecda9398dc50fffb50a126e1c39835aade1489ddd8cbc0e9b317d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// Retained cr-e37r evidence records v4. The b.z6v merge changes only the
// caller-contract input; all four send/admission files and ResultMatches stay
// unchanged. Keep v4's exact hashes for evidence loading, never for new setup.
var retainedV4ContractInputs = map[string]string{
	"docs/caller-contract.md":               "f031f4e70a3b8b5038e61141d91936f5d7f1edec0c9709d4fafff601fde8d8ba",
	"pkg/api/sendkeys.go":                   "65aea33f988ecda9398dc50fffb50a126e1c39835aade1489ddd8cbc0e9b317d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// Retained cr-e37q evidence records v3. The b.5to merge changes only the
// caller-contract input; all four send/admission files and ResultMatches stay
// unchanged. Keep v3's exact hashes for evidence loading, never for new setup.
var retainedV3ContractInputs = map[string]string{
	"docs/caller-contract.md":               "97faadca25d551b5686205bde54c8f97a3f982af846bca86e16dcde4ef83e93d",
	"pkg/api/sendkeys.go":                   "65aea33f988ecda9398dc50fffb50a126e1c39835aade1489ddd8cbc0e9b317d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "429f8bb650037490a822e49e57b61e0df2a647a8b4f580ff4ffd87e5534404e6",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// Retained cr-e37i evidence records v2. The merged Claude delivery and fresh
// input changes do not change Codex send results: freshClaude requires Claude,
// and Codex keeps its first-read path and pending hook observation. Preserve
// v2's exact hashes for evidence loading, never for new setup.
var retainedV2ContractInputs = map[string]string{
	"docs/caller-contract.md":               "3104062b58050e40340ef010365a115735886c15b9d700c08fa5c6073a2a8bb9",
	"pkg/api/sendkeys.go":                   "9064b090ebd1c0fa96d04a61af2728146ba73fe33b04d4b0f1b614f179c65e0d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "6799b57419c51b3eb88d4c4b04ce92b4e96ba3e75c2f494686341d7e39283586",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

// Retained cr-e37d evidence records v1. The v2 pause-only doc correction and
// v3's Claude-only changes preserve SR-4.1, SR-4.2 and D7's Codex send results.
// Keep v1's exact original hashes for evidence loading, never for new setup.
var retainedContractInputs = map[string]string{
	"docs/caller-contract.md":               "23efd31146596be50a81ebe38833ef44affe689aeb64fbed1711b5f263e5a2b0",
	"pkg/api/sendkeys.go":                   "9064b090ebd1c0fa96d04a61af2728146ba73fe33b04d4b0f1b614f179c65e0d",
	"pkg/api/sendkeys_trail.go":             "731ad93a28c2e01df7e5ee41e50ab515a55f6428ea4786a0bbe731ccbbe8b54f",
	"pkg/api/sendkeys_legacy_submission.go": "6799b57419c51b3eb88d4c4b04ce92b4e96ba3e75c2f494686341d7e39283586",
	"pkg/api/input_admission.go":            "c50c7f5affa4582ec35cc6b5eb95e7962263e545319e9ec7c1d86ee241736ff3",
}

type contractPin struct {
	SHA256   string
	Location string
}

// Capture the declaration line, so retaining another profile cannot stale it.
func reviewedContractPin(hash string) contractPin {
	_, file, line, _ := runtime.Caller(1)
	return contractPin{SHA256: hash, Location: fmt.Sprintf("test/claude-live/codexreadiness/%s:%d", filepath.Base(file), line)}
}

type Profile struct {
	ID             string            `json:"id"`
	Inputs         map[string]string `json:"inputs"`
	PendingSeconds int               `json:"pending_seconds"`

	// Only section-pinned profiles retain the original document for offline review.
	CallerContract []byte `json:"caller_contract,omitempty"`
}

// contractInputPaths includes the whole document even though only its selected
// sections have a fixed current pin. Fixtures must retain the same actual assets.
func contractInputPaths() []string {
	paths := []string{callerContractPath}
	for path := range contractInputs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func LoadProfile(kit string) (Profile, error) {
	p := Profile{ID: currentProfileID, PendingSeconds: 20, Inputs: map[string]string{}}
	for _, path := range contractInputPaths() {
		b, err := runner.Read(kit, "readiness/"+path)
		if err != nil {
			return p, err
		}
		p.Inputs[path] = runner.Digest(b)
		if path == callerContractPath {
			p.CallerContract = b
			if err := p.validateCallerContract(); err != nil {
				return p, err
			}
		} else if p.Inputs[path] != contractInputs[path] {
			return p, fmt.Errorf("unsupported send contract: %s changed", path)
		}
	}
	return p, p.Validate()
}

// Recompute both digests from retained bytes. A claimed section digest alone
// would not bind the reviewed sections to the document in the kit manifests.
func (p Profile) validateCallerContract() error {
	if len(p.CallerContract) == 0 {
		return errors.New("missing caller contract bytes for section-pinned profile")
	}
	fullHash := runner.Digest(p.CallerContract)
	if p.Inputs[callerContractPath] != fullHash {
		return errors.New("caller contract bytes do not match whole-file provenance")
	}
	pin := callerContractPin
	if p.ID == retainedV42ProfileID {
		pin = retainedV42CallerContractPin
	} else if p.ID == retainedV41ProfileID {
		pin = retainedV41CallerContractPin
	} else if p.ID == retainedV40ProfileID {
		pin = retainedV40CallerContractPin
	} else if p.ID == retainedV39ProfileID {
		pin = retainedV39CallerContractPin
	} else if p.ID == retainedV38ProfileID {
		pin = retainedV38CallerContractPin
	} else if p.ID == retainedV37ProfileID {
		pin = retainedV37CallerContractPin
	}
	// V37 through v43 share the same reviewed selector/classification. Each
	// retained profile recomputes its section digest from whole-file-bound bytes.
	selected, err := callerContractSectionsV37(p.CallerContract)
	sectionHash := runner.Digest(selected)
	if err != nil || sectionHash != pin.SHA256 {
		diagnostic := fmt.Sprintf("unsupported send contract: %s changed; profile %s; pin %s; actual sha256 %s", callerContractPath, p.ID, pin.Location, fullHash)
		if err != nil {
			return fmt.Errorf("%s; section selection failed: %w; re-read the contract before updating the pin", diagnostic, err)
		}
		return fmt.Errorf("%s; actual section sha256 %s; re-read the contract before updating the pin", diagnostic, sectionHash)
	}
	return nil
}

func (p Profile) Validate() error {
	if p.ID == currentProfileID || p.ID == retainedV42ProfileID || p.ID == retainedV41ProfileID || p.ID == retainedV40ProfileID || p.ID == retainedV39ProfileID || p.ID == retainedV38ProfileID || p.ID == retainedV37ProfileID {
		inputs := contractInputs
		if p.ID == retainedV42ProfileID {
			inputs = retainedV42ContractInputs
		} else if p.ID == retainedV41ProfileID {
			inputs = retainedV41ContractInputs
		} else if p.ID == retainedV40ProfileID {
			inputs = retainedV40ContractInputs
		} else if p.ID == retainedV39ProfileID {
			inputs = retainedV39ContractInputs
		} else if p.ID == retainedV38ProfileID {
			inputs = retainedV38ContractInputs
		} else if p.ID == retainedV37ProfileID {
			inputs = retainedV37ContractInputs
		}
		if p.PendingSeconds != 20 || len(p.Inputs) != len(inputs)+1 {
			return errors.New("unknown send-result profile")
		}
		for name, hash := range inputs {
			if p.Inputs[name] != hash {
				return errors.New("unqualified contract provenance")
			}
		}
		return p.validateCallerContract()
	}
	var inputs map[string]string
	switch p.ID {
	case retainedV36ProfileID:
		inputs = retainedV36ContractInputs
	case retainedV35ProfileID:
		inputs = retainedV35ContractInputs
	case retainedV34ProfileID:
		inputs = retainedV34ContractInputs
	case retainedV33ProfileID:
		inputs = retainedV33ContractInputs
	case retainedV32ProfileID:
		inputs = retainedV32ContractInputs
	case retainedV31ProfileID:
		inputs = retainedV31ContractInputs
	case retainedV30ProfileID:
		inputs = retainedV30ContractInputs
	case retainedV29ProfileID:
		inputs = retainedV29ContractInputs
	case retainedV28ProfileID:
		inputs = retainedV28ContractInputs
	case retainedV27ProfileID:
		inputs = retainedV27ContractInputs
	case retainedV26ProfileID:
		inputs = retainedV26ContractInputs
	case retainedV25ProfileID:
		inputs = retainedV25ContractInputs
	case retainedV24ProfileID:
		inputs = retainedV24ContractInputs
	case retainedV23ProfileID:
		inputs = retainedV23ContractInputs
	case retainedV22ProfileID:
		inputs = retainedV22ContractInputs
	case retainedV21ProfileID:
		inputs = retainedV21ContractInputs
	case retainedV20ProfileID:
		inputs = retainedV20ContractInputs
	case retainedV19ProfileID:
		inputs = retainedV19ContractInputs
	case retainedV18ProfileID:
		inputs = retainedV18ContractInputs
	case retainedV17ProfileID:
		inputs = retainedV17ContractInputs
	case retainedV16ProfileID:
		inputs = retainedV16ContractInputs
	case retainedV15ProfileID:
		inputs = retainedV15ContractInputs
	case retainedV14ProfileID:
		inputs = retainedV14ContractInputs
	case retainedV13ProfileID:
		inputs = retainedV13ContractInputs
	case retainedV12ProfileID:
		inputs = retainedV12ContractInputs
	case retainedV11ProfileID:
		inputs = retainedV11ContractInputs
	case retainedV10ProfileID:
		inputs = retainedV10ContractInputs
	case retainedV9ProfileID:
		inputs = retainedV9ContractInputs
	case retainedV8ProfileID:
		inputs = retainedV8ContractInputs
	case retainedV7ProfileID:
		inputs = retainedV7ContractInputs
	case retainedV6ProfileID:
		inputs = retainedV6ContractInputs
	case retainedV5ProfileID:
		inputs = retainedV5ContractInputs
	case retainedV4ProfileID:
		inputs = retainedV4ContractInputs
	case retainedV3ProfileID:
		inputs = retainedV3ContractInputs
	case retainedV2ProfileID:
		inputs = retainedV2ContractInputs
	case retainedProfileID:
		inputs = retainedContractInputs
	default:
		return errors.New("unknown send-result profile")
	}
	if len(p.CallerContract) != 0 {
		return errors.New("unexpected caller contract bytes for whole-file profile")
	}
	if p.PendingSeconds != 20 || len(p.Inputs) != len(inputs) {
		return errors.New("unknown send-result profile")
	}
	for name, hash := range inputs {
		if p.Inputs[name] != hash {
			return errors.New("unqualified contract provenance")
		}
	}
	return nil
}

// Check exact campaign assets before installing or dispatching a new phase.
// A matching section pin does not permit switching whole-document provenance.
func (p Profile) validateKitInputs(k runner.Kit) error {
	for name, hash := range p.Inputs {
		if k.Files["readiness/"+name].SHA256 != hash {
			return errors.New("profile does not match candidate kit assets")
		}
	}
	return nil
}

// ResultMatches does not infer delivery from a reply. Whole-input and turn
// observations are independent checks. A pre-input refusal never matches.
func (p Profile) ResultMatches(path, form string, c runner.Command, data []byte) bool {
	if p.Validate() != nil || (path != "waiting" && path != "pending") || c.Timeout || c.SpawnError != "" {
		return false
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(data, &result) != nil || result == nil {
		return false
	}
	if c.ExitCode == 0 {
		return len(result) == 0
	}
	// b.jf1: profiles before v22 described waiting transport success only.
	// Manual input keeps its narrower result contract in every profile.
	if form != "ordinary" || path == "waiting" && p.ID != currentProfileID && p.ID != retainedV42ProfileID && p.ID != retainedV41ProfileID && p.ID != retainedV40ProfileID && p.ID != retainedV39ProfileID && p.ID != retainedV38ProfileID && p.ID != retainedV37ProfileID && p.ID != retainedV36ProfileID && p.ID != retainedV35ProfileID && p.ID != retainedV34ProfileID && p.ID != retainedV33ProfileID && p.ID != retainedV32ProfileID && p.ID != retainedV31ProfileID && p.ID != retainedV30ProfileID && p.ID != retainedV29ProfileID && p.ID != retainedV28ProfileID && p.ID != retainedV27ProfileID && p.ID != retainedV26ProfileID && p.ID != retainedV25ProfileID && p.ID != retainedV24ProfileID && p.ID != retainedV23ProfileID && p.ID != retainedV22ProfileID {
		return false
	}
	var name string
	if json.Unmarshal(result["err_name"], &name) != nil || name != "ErrSubmissionUnconfirmed" {
		return false
	}
	var details map[string]any
	if json.Unmarshal(result["err_details"], &details) != nil {
		return false
	}
	_, hasOutcome := details["outcome"]
	state, ok := details["row_state"].(string)
	return !hasOutcome && ok && state != "" && details["keys_sent"] == true && details["submission_confirmed"] == false
}
