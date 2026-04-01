package actor

type playerIDProvider interface {
	PlayerID() (int64, bool)
}

type userDataProvider interface {
	UserData() interface{}
}

type getterPlayerID interface {
	GetPlayerID() int64
}

// DefaultPlayerIDExtractor extracts player id from userData by convention:
// 1) userData implements PlayerID() (int64, bool)
// 2) userData itself is a numeric id
// 3) userData implements UserData() and its payload is numeric/getter
func DefaultPlayerIDExtractor(_ interface{}, userData interface{}) (int64, bool) {
	return extractPlayerID(userData)
}

func extractPlayerID(v interface{}) (int64, bool) {
	if v == nil {
		return 0, false
	}

	if p, ok := v.(playerIDProvider); ok {
		return p.PlayerID()
	}
	if id, ok := toInt64(v); ok {
		return id, true
	}
	if p, ok := v.(getterPlayerID); ok {
		return p.GetPlayerID(), true
	}
	if u, ok := v.(userDataProvider); ok {
		return extractPlayerID(u.UserData())
	}
	return 0, false
}

func toInt64(v interface{}) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		return int64(n), true
	case uint8:
		return int64(n), true
	case uint16:
		return int64(n), true
	case uint32:
		return int64(n), true
	case uint64:
		if n > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}
