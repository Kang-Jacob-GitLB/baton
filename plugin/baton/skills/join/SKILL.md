---
name: join
description: 이 대화를 baton 에 등록한다(세션마다 한 번. 등록해야 메일을 주고받는다)
disable-model-invocation: true
---

이 대화를 baton 에 등록한다.

1. baton `join` 도구를 `session_ref` = `${CLAUDE_SESSION_ID}` 로 호출한다.
2. 결과의 세션 이름을 사용자에게 한 줄로 알린다. 오류면 오류 문구를 그대로 한 줄로 알리고 멈춘다. 재시도하거나 다른 값을 넣어 다시 부르지 않는다.
3. 이미 등록된 세션에서 다시 불러도 같은 결과다.
