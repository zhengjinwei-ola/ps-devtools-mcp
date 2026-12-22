package processlogs

import "context"

// Compile-time structural assertions: the adminconsole log endpoints require
// exactly these signatures on *Service. A signature drift breaks the build
// here instead of turning the endpoints into runtime 503s.
var (
	_ interface {
		Follow(ctx context.Context, input FollowInput) (FollowOutput, error)
	} = (*Service)(nil)
	_ interface {
		Search(ctx context.Context, input SearchInput) (SearchOutput, error)
	} = (*Service)(nil)
)
