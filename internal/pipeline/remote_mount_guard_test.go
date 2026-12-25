package pipeline

import (
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestSweepCoverApplicability_RemoteMountGuard(t *testing.T) {
	for _, prov := range []string{database.ProviderRemoteMA, database.ProviderSuwayomi} {
		incLocal, incRemote := sweepCoverApplicability(database.Library{ProviderType: prov}, true, true)
		if incLocal || incRemote {
			t.Fatalf("provider %q sweepCoverApplicability = (%v,%v), want (false,false)", prov, incLocal, incRemote)
		}
	}

	// Union with local + remote_ma: remote mount layer must NOT enable physical remote cover extraction.
	unionOnlyLocalAndVirtual := database.Library{
		ProviderType: database.ProviderUnion,
		UnionLayers: []database.UnionLayer{
			{ProviderType: database.ProviderLocal},
			{ProviderType: database.ProviderRemoteMA},
			{ProviderType: database.ProviderSuwayomi},
		},
	}
	incLocal, incRemote := sweepCoverApplicability(unionOnlyLocalAndVirtual, true, true)
	if !incLocal || incRemote {
		t.Fatalf("local+virtual union sweepCoverApplicability = (%v,%v), want (true,false)", incLocal, incRemote)
	}

	// Union with remote_ma + gdrive: gdrive IS a physical archive provider so remote stays true.
	unionWithGDrive := database.Library{
		ProviderType: database.ProviderUnion,
		UnionLayers: []database.UnionLayer{
			{ProviderType: database.ProviderRemoteMA},
			{ProviderType: database.ProviderGDrive},
		},
	}
	incLocal, incRemote = sweepCoverApplicability(unionWithGDrive, true, true)
	if incLocal || !incRemote {
		t.Fatalf("virtual+gdrive union sweepCoverApplicability = (%v,%v), want (false,true)", incLocal, incRemote)
	}
}
