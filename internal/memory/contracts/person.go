package contracts

import "context"

// PersonQuery binds retrieval to a verified inbound message and optional resolved subject.
// PersonQuery 将召回绑定到已验证的入站消息及可选的已解析主体。
type PersonQuery struct {
	ProfileRequest
	Category string
}
type PersonValue struct {
	Category, Value string
	Source          int64
}
type PersonResult struct {
	MatchedName         string `json:"-"`
	UserID              int64
	Version, Resolution string
	Values              []PersonValue
	Ambiguous           bool
}
type PersonReader interface {
	RecallPerson(context.Context, PersonQuery) (PersonResult, error)
}
type PersonRead struct {
	Subject  int64  `json:"subject"`
	Category string `json:"category"`
	Person   int64  `json:"person"`
}

func TrackPerson(ctx context.Context, reader PersonReader, q PersonQuery, result PersonResult) {
	reads, _ := ctx.Value(runReadsKey{}).(*RunReads)
	if reads == nil || len(result.Values) == 0 {
		return
	}
	reads.mu.Lock()
	defer reads.mu.Unlock()
	reads.dependencies = append(reads.dependencies, ReadDependency{ID: result.Version, Person: &PersonRead{q.UserID, q.Category, result.UserID}})
	reads.checks = append(reads.checks, func(call context.Context) error {
		now, err := reader.RecallPerson(call, q)
		if err != nil || now.Version != result.Version {
			return ErrReadChanged
		}
		return nil
	})
}
