# License Compatibility Audit

Date: 2026-12-15

## Conclusion

The proposed Business Source License 1.1 can be applied to GoFile's own code without a direct conflict identified in the reviewed components, provided all third-party obligations are retained. BSL is source-available and is not an OSI-approved open-source license. GoFile must not be described as “open source under a non-commercial open-source license.”

The additional use grant permits non-commercial production use and requires a paid commercial license for commercial purposes. It applies only to GoFile's own code, not to third-party projects or their users.

## Component review

| Component | License finding | Compatibility and required action |
| --- | --- | --- |
| MetaCubeX/mihomo | MIT | Commercial and non-commercial use is allowed. Include the license and copyright notice. No GPL restriction was found in the reviewed LICENSE file. |
| Font Awesome Free 6.4.0 | Icons: CC BY 4.0; Fonts: SIL OFL 1.1; Code: MIT | Preserve `web/vendor/fontawesome/LICENSE.txt` and attribution for icons, fonts and code. |
| zalando/go-keyring | MIT | Include license and copyright notice. |
| Go, x/crypto, x/net, SFTP, go-smb2 | BSD-2-Clause or BSD-3-Clause | Preserve notices and disclaimers in source and distribution materials. |
| gopkg.in/yaml.v3 | MIT and Apache-2.0 | Preserve both applicable license notices. |
| anacrolix/torrent | MPL-2.0 | Keep MPL-covered source files available under MPL-2.0. The BSL must not limit recipients' MPL rights. |
| go-sql-driver/mysql | MPL-2.0 | Same file-level source and notice obligations as above. |
| 7-Zip | LGPL-2.1, BSD licenses, unRAR restriction | 7-Zip explicitly permits use in commercial organizations. Do not create RAR archives or use the code to develop a RAR/WinRAR-compatible archiver. Reproduce license information for binary distributions. |
| gowebdav | BSD-3-Clause | Preserve copyright and disclaimer; do not use the holder's name for endorsement without permission. |
| jlaffaye/ftp | MIT | Include copyright and permission notice. |
| geoffgarside/ber | BSD-3-Clause | Preserve copyright and disclaimer. |

## Distribution requirements

- `LICENSE` contains BSL terms, the non-commercial additional use grant, commercial paid-license requirement, the 2030-12-15 change date, and Apache-2.0 change license.
- `THIRD_PARTY_NOTICES.md` and `licenses/` preserve third-party licenses and attribution.
- The `internal/smb2/LICENSE` upstream license is retained.
- GoFile's optional Mihomo installer uses an official upstream binary and license; no modified Mihomo binary is distributed in this repository.
- RAR creation remains disabled in the product.

This is a source and license review, not formal legal advice. A full dependency review can be refreshed with `go list -m all` and `go mod download`; license terms of upstream projects may change in later versions.
