# Pinned visual fonts

The visual browser uses only these two font files through `../fonts.conf`.
The fontconfig file has one relative font directory and no host or user font
paths or imported configuration. Its three matching rules reproduce the
Noto Sans selection and slight hinting used by the approved PNGs. The visual
gate also checks the Chromium platform font actually used by the sidebar and
table text.
The adapted fontconfig rules retain their upstream notice in
`../FONTCONFIG-LICENSE`.

| File | Upstream package and version | Exact package source | Package SHA-256 | Font SHA-256 | License |
| --- | --- | --- | --- | --- | --- |
| `NotoSans[wght].ttf` | Fedora `google-noto-sans-vf-fonts` 20251201-2.fc44 | https://kojipkgs.fedoraproject.org/packages/google-noto-fonts/20251201/2.fc44/noarch/google-noto-sans-vf-fonts-20251201-2.fc44.noarch.rpm | `c498bbdb48e9bc77dc4efa7ac9ad978ce9325526d056a1040b3d2ac1e1a19baa` | `fb53504de62e767a54695416123d68d67f71c9b69722175184ad56e7dd13547b` | OFL-1.1 (`OFL.txt`) |
| `LiberationMono-Regular.ttf` | Fedora `liberation-mono-fonts` 2.1.5-15.fc44 | https://kojipkgs.fedoraproject.org/packages/liberation-fonts/2.1.5/15.fc44/noarch/liberation-mono-fonts-2.1.5-15.fc44.noarch.rpm | `e72432ffed25f60e1223f47c8c571065dd9cf7060e05d7cc8fa467654ffd5a17` | `f2b83c763e8afd21709333370bed4774337fae82267937e2b5aea7e2fbd922c1` | OFL-1.1-RFN (`LIBERATION-LICENSE`) |

The package names, versions and SPDX license expressions above were read from
`rpm -qp --qf '%{NAME} %{VERSION}-%{RELEASE} %{LICENSE}\n'` on the exact
linked RPMs. `rpm -qp --dump` listed the same font digests as `sha256sum` on
the committed files. The linked RPM SHA-256 values were checked separately.
The retained license texts are next to their fonts. Italic, bold and Noto
Sans Mono files were removed after the offline 20-region gate passed with only
these two files.
