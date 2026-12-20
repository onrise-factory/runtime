package events

const SourceGitHub = "github"
const (
	IssueOpened         = "issue_opened"
	IssueLabeled        = "issue_labeled"
	IssueCommentCreated = "issue_comment_created"
)

type Trigger struct {
	Event  string
	Filter map[string]string
}
type PR struct {
	Owner, Repo string
	Number      int
}

func Supported(source, event string) bool {
	return source == SourceGitHub && len(FilterKeys(event)) > 0
}

func FilterKeys(event string) []string {
	switch event {
	case IssueOpened, IssueLabeled:
		return []string{"label", "title", "author"}
	case IssueCommentCreated:
		return []string{"author", "body"}
	default:
		return nil
	}
}
