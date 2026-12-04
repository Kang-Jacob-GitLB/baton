# 웹 콘솔 내장 글꼴

콘솔은 CSP `default-src 'self'` 아래에서 돌기 때문에 외부 글꼴 CDN 을 쓸 수 없다. 글꼴은 서브셋한 woff2 로 바이너리에 embed 한다.
`/console/static/fonts/<이름>.woff2` 로 서빙하며(`internal/server/console_static.go` 허용 목록), `app.css` 의 `@font-face` 가 `url("fonts/<이름>.woff2")` 로 부른다.

## 파일

| 파일 | 글꼴·굵기 | 크기(바이트) | 서브셋 woff2 SHA-256 |
|---|---|---|---|
| `barlow-condensed-700.woff2` | Barlow Condensed Bold | 14808 | `596a47eb5e8910956aaef79f378231ecd83dd19a0c694e319d6b99dbaf769017` |
| `barlow-condensed-800.woff2` | Barlow Condensed ExtraBold | 14800 | `0905823642c3f1e631aad85d1f7f7a85ee82c11208262fb9f8fcd70360797872` |
| `noto-sans-kr-400.woff2` | Noto Sans CJK KR Regular | 174216 | `a9dab6320abeab9fa0350ccfd01b56085637dab16bb3737c23951595511cb4b2` |
| `noto-sans-kr-500.woff2` | Noto Sans CJK KR Medium | 173892 | `68022ac28541a32297c41de2674a5d765b582b30e68833aed5ce8f3ece7277fa` |
| `noto-sans-kr-700.woff2` | Noto Sans CJK KR Bold | 177172 | `3971b0b54224cf71de98e654d87072bba4dd9745356e2a002ffbe8a1b6369c7d` |

합계 554888 바이트. 라이선스 원문은 `OFL-BarlowCondensed.txt`, `OFL-NotoSansKR.txt`(둘 다 SIL OFL 1.1).

## 원본

- Barlow Condensed: <https://github.com/google/fonts/tree/main/ofl/barlowcondensed> 의 `BarlowCondensed-Bold.ttf`, `BarlowCondensed-ExtraBold.ttf`, `OFL.txt`.
  원본 SHA-256: Bold `e476562ec9c1e16cf16475895b511f08c804f438cc9a9f80a44ea50a0eeb5b65`, ExtraBold `724c9c25952d5f4a2d87185d9767aa006144c5f0d944dc05bf7d5d603551c260`, OFL.txt `186d750eb496a4c17a76385f82be6aea2ac1cf2de074a811d63786cf374ea73f`.
- Noto Sans KR: Noto Sans CJK(<https://github.com/notofonts/noto-cjk>)의 TTC 에서 KR 인덱스(1)를 뽑았다. 시험한 TTC 는 Debian/Ubuntu `fonts-noto-cjk` 1:20190409 패키지의 `NotoSansCJK-{Regular,Medium,Bold}.ttc` 다.
  원본 SHA-256: Regular `5dcd1c336cc9344cb77c03a0cd8982ca8a7dc97d620fd6c9c434e02dcb1ceeb3`, Medium `fad9e409749406abc69ac32e1d013451a610d43c8afdd2ca238295c223e5567e`, Bold `0c066cc1f22541fd9e138190de26dc480a4b8221bef5321e27e7b7802b26ee5e`.
  라이선스 원문은 위 저장소 `Sans/LICENSE`(SHA-256 `6a73f9541c2de74158c0e7cf6b0a58ef774f5a780bf191f2d7ec9cc53efe2bf2`)에 글꼴 이름 표의 저작권 문구를 앞에 붙인 것이다.

## Reserved Font Name

두 라이선스 모두 저작권 문구 뒤에 Reserved Font Name 을 지정하지 않는다(Barlow 는 `OFL.txt` 첫 줄, Noto 는 글꼴 이름 표 ID 0 에서 확인). 그래서 서브셋(수정본)도 원래 글꼴 이름을 유지한다.
CSS 의 `font-family` 는 `Barlow Condensed`, `Noto Sans KR` 이다(Noto 는 내부 이름이 `Noto Sans CJK KR` 이지만 CSS 이름은 임의다).

## 서브셋 방법

`fonttools`, `brotli` 로 만들었다(`pyftsubset`, fonttools 4.69.1).

```sh
# Barlow Condensed(글자 목록 = Basic Latin + Latin-1 + · – — ‘ ’ “ ” … → ← × % : / #. 이 글꼴에는 → ← 글리프가 없다)
pyftsubset BarlowCondensed-Bold.ttf --text-file=latin-chars.txt --flavor=woff2 --no-hinting --desubroutinize \
  --layout-features='*' --name-IDs=0,1,2,3,4,6,13,14 --output-file=barlow-condensed-700.woff2
# Noto Sans KR (TTC 의 KR 인덱스 1)
pyftsubset NotoSansCJK-Regular.ttc --font-number=1 --text-file=kr-chars.txt --flavor=woff2 --no-hinting \
  --layout-features='kern,liga,ccmp,locl,mark,mkmk' --name-IDs=0,1,2,3,4,6,7,13,14 --output-file=noto-sans-kr-400.woff2
```

`kr-chars.txt` 는 아래의 합집합이다(2592자).

- ASCII 인쇄 문자
- KS X 1001 한글 2350자(EUC-KR 0xB0A1–0xC8FE 를 디코드)
- 한글 호환 자모 U+3131–318E
- 문장부호·기호: `· … “ ” ‘ ’ 「 」 『 』 《 》 〈 〉 → ← ↑ ↓ ✓ ※ — – × ± ° ℃` 등, 전각 공백·`、`·`。`
- `internal/console/static/` 의 `app.js`, `index.html`, `app.css`, `*.svg` 에 실제로 나오는 모든 비ASCII 글자(519자)

원본에 글리프가 없어 빠진 글자는 `✕`(U+2715), `✗`(U+2717)이다. 이 글자는 시스템 글꼴로 대체된다. 콘솔 자산에 새 한자·특수 기호를 넣으면 이 목록에 없는 글자는 시스템 글꼴로 대체되니, 필요하면 위 합집합을 다시 뽑아 서브셋을 새로 만든다.
