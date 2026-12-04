package server

// SetHashHook 은 외부 시험 패키지가 비밀번호 해시 구간에 끼어들게 한다.
func (s *Server) SetHashHook(f func()) { s.hashHook = f }
