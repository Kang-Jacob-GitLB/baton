---
name: leave
description: 이 대화의 baton 등록을 끝낸다(이후 재개해도 자동으로 등록되지 않는다)
disable-model-invocation: true
---

이 대화의 baton 등록을 끝낸다.

1. baton `leave` 도구를 `session_ref` = `${CLAUDE_SESSION_ID}` 로 호출한다.
2. 결과를 사용자에게 한 줄로 알린다. 오류면 오류 문구를 그대로 한 줄로 알리고 멈춘다.
3. 다시 쓰려면 `/baton:join` 을 하라고 덧붙인다.
