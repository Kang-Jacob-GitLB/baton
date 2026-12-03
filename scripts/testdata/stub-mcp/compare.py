"""스텁 MCP 응답 비교기: compare.py GOT WANT
GOT·WANT 는 줄 단위 JSON. 줄 수와 각 줄의 JSON 값이 같아야 하고(키 순서 무관), GOT 은 ASCII 만 담아야 한다."""
import json
import sys

got = open(sys.argv[1], "rb").read()
want = open(sys.argv[2], "rb").read()
try:
    got.decode("ascii")
except UnicodeDecodeError:
    sys.exit("출력에 ASCII 가 아닌 바이트가 있다")
g = got.decode().splitlines()
w = want.decode("utf-8").splitlines()
if len(g) != len(w):
    sys.exit("줄 수 불일치: got %d want %d\n%s" % (len(g), len(w), got.decode()))
ANY = "<any>"  # 기대값이 "<any>" 문자열이면 비어 있지 않은 문자열이면 된다(런처 버전처럼 구현마다 다른 값)


def same(a, b):
    if b == ANY:
        return isinstance(a, str) and a != ""
    if isinstance(b, dict):
        return isinstance(a, dict) and a.keys() == b.keys() and all(same(a[k], b[k]) for k in b)
    if isinstance(b, list):
        return isinstance(a, list) and len(a) == len(b) and all(same(x, y) for x, y in zip(a, b))
    return a == b and type(a) == type(b)


for i, (a, b) in enumerate(zip(g, w)):
    if not same(json.loads(a), json.loads(b)):
        sys.exit("%d번째 줄 불일치\n got:  %s\n want: %s" % (i + 1, a, b))
if got and not got.endswith(b"\n"):
    sys.exit("마지막 줄에 개행이 없다")
