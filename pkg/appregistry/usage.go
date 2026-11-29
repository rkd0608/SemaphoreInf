package appregistry

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

// DefaultOrgStorageBytes is the per-organization platform-registry storage cap (ADR-118 §6;
// 100 GiB by the user's decision, 2026-11-29). An operator may set another cap per organization.
const DefaultOrgStorageBytes int64 = 100 << 30

// UsageReader reports how much platform-registry storage an organization's app repositories
// hold. apps names every app of the organization whose repository may still exist.
type UsageReader interface {
	OrgStorageBytes(ctx context.Context, org string, apps []string) (int64, error)
}

// ECRUsageAPI is the read-only ECR call the storage sum uses. It is scoped to the platform
// repositories like the rest of the API's registry policy; no account-wide listing is needed.
type ECRUsageAPI interface {
	DescribeImages(context.Context, *ecr.DescribeImagesInput, ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error)
}

// maxUsagePages bounds one repository's image listing, so a huge repository cannot stall
// credential issuance.
const maxUsagePages = 200

// OrgStorageBytes sums the image sizes ECR reports for the organization's app repositories. A
// repository that does not exist yet holds nothing. ECR reports each image's compressed size, so
// layers shared between images are counted once per image: the sum can exceed the bytes actually
// stored, never undercount.
func (e *ECRIssuer) OrgStorageBytes(ctx context.Context, org string, apps []string) (int64, error) {
	if e.cfg.Usage == nil {
		return 0, errors.New("appregistry: no ECR usage client configured")
	}
	var total int64
	for _, app := range apps {
		repo, err := e.cfg.Layout.Repository(org, app)
		if err != nil {
			return 0, err
		}
		var next *string
		for page := 0; ; page++ {
			if page == maxUsagePages {
				return 0, fmt.Errorf("appregistry: too many images in %s to sum storage", repo)
			}
			out, err := e.cfg.Usage.DescribeImages(ctx, &ecr.DescribeImagesInput{RepositoryName: aws.String(repo), NextToken: next, MaxResults: aws.Int32(1000)})
			var missing *ecrtypes.RepositoryNotFoundException
			if errors.As(err, &missing) {
				break
			}
			if err != nil {
				return 0, fmt.Errorf("appregistry: list images in %s: %w", repo, err)
			}
			for _, image := range out.ImageDetails {
				total += aws.ToInt64(image.ImageSizeInBytes)
			}
			if next = out.NextToken; next == nil {
				break
			}
		}
	}
	return total, nil
}
