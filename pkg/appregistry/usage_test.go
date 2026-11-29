package appregistry

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

type fakeECRUsage struct {
	pages map[string][][]int64 // repository -> pages of image sizes
	seen  []string
	fail  error
}

func (f *fakeECRUsage) DescribeImages(_ context.Context, in *ecr.DescribeImagesInput, _ ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error) {
	repo := aws.ToString(in.RepositoryName)
	f.seen = append(f.seen, repo)
	if f.fail != nil {
		return nil, f.fail
	}
	pages, ok := f.pages[repo]
	if !ok {
		return nil, &ecrtypes.RepositoryNotFoundException{Message: aws.String("missing")}
	}
	page := 0
	if in.NextToken != nil {
		page = int(aws.ToString(in.NextToken)[0] - '0')
	}
	out := &ecr.DescribeImagesOutput{}
	for _, size := range pages[page] {
		out.ImageDetails = append(out.ImageDetails, ecrtypes.ImageDetail{ImageSizeInBytes: aws.Int64(size)})
	}
	if page+1 < len(pages) {
		out.NextToken = aws.String(string(rune('0' + page + 1)))
	}
	return out, nil
}

func TestOrgStorageBytesSumsEveryPageOfTheOrganizationsRepositories(t *testing.T) {
	usage := &fakeECRUsage{pages: map[string][][]int64{
		"sema/org_ab12/one": {{100, 200}, {300}},
		"sema/org_ab12/two": {{5}},
	}}
	issuer := newTestECRIssuer(t, &fakeSTS{}, &fakeECRAdmin{}, &fakeECRToken{})
	issuer.cfg.Usage = usage
	total, err := issuer.OrgStorageBytes(t.Context(), "org_ab12", []string{"one", "two", "never-pushed"})
	if err != nil || total != 605 {
		t.Fatalf("total = %d, %v", total, err)
	}
	if len(usage.seen) != 4 {
		t.Fatalf("calls = %v, want two pages of one, one of two and the missing repository", usage.seen)
	}
	usage.fail = errors.New("throttled")
	if _, err := issuer.OrgStorageBytes(t.Context(), "org_ab12", []string{"one"}); err == nil {
		t.Fatal("an ECR failure was counted as zero")
	}
	if _, err := issuer.OrgStorageBytes(t.Context(), "org_ab12", []string{"../x"}); err == nil {
		t.Fatal("an invalid app name was summed")
	}
	issuer.cfg.Usage = nil
	if _, err := issuer.OrgStorageBytes(t.Context(), "org_ab12", nil); err == nil {
		t.Fatal("no usage client did not refuse")
	}
}
