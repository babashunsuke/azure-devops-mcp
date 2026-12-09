package pat

import (
	"context"
	"errors"

	"github.com/babashunsuke/azure-devops-mcp/internal/azuredevops"
)

// VerifyProbes reads every configured item using the supplied live client.
// It never returns Work Item text or raw API errors.
func VerifyProbes(ctx context.Context, client *azuredevops.Client, probes []Probe) error {
	if len(probes) == 0 {
		return errors.New("no activation probes configured")
	}
	for _, p := range probes {
		item, err := client.GetWorkItem(ctx, p.WorkItemID, azuredevops.GetWorkItemOptions{Project: p.Project, Expand: azuredevops.ExpandFields})
		if err != nil || item == nil || item.ID != p.WorkItemID {
			return errors.New("activation Work Item read verification failed")
		}
	}
	return nil
}
