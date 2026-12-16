# Third-Party Notices

GoFile uses third-party projects under their own licenses. The GoFile BSL and commercial licensing terms apply only to GoFile's own code and do not replace these licenses or impose additional fees on third-party components.

| Project | Use | License | Project / license evidence |
| --- | --- | --- | --- |
| Go and Go standard library | Backend, HTTP service and local file operations | BSD-3-Clause | https://go.dev/LICENSE |
| ip7z/7zip 26.06 | ZIP, 7z, TAR, RAR and ISO processing | LGPL-2.1, BSD-2-Clause, BSD-3-Clause and unRAR restriction | https://www.7-zip.org/license.txt |
| anacrolix/torrent v1.63.0 | BitTorrent download | MPL-2.0 | https://github.com/anacrolix/torrent/blob/master/LICENSE |
| go-sql-driver/mysql v1.11.0 | MySQL driver | MPL-2.0 | https://github.com/go-sql-driver/mysql/blob/master/LICENSE |
| studio-b12/gowebdav v0.13.0 | WebDAV access | BSD-3-Clause | https://github.com/studio-b12/gowebdav/blob/master/LICENSE |
| jlaffaye/ftp v0.2.4 | FTP access | MIT | https://github.com/jlaffaye/ftp/blob/master/LICENSE |
| pkg/sftp v1.13.13 | SFTP access | BSD-2-Clause | https://github.com/pkg/sftp/blob/master/LICENSE |
| hirochachacha/go-smb2 v1.1.0 | SMB2 implementation with GoFile's minimal security patch | BSD-3-Clause | https://github.com/hirochachacha/go-smb2/blob/master/LICENSE and `internal/smb2/LICENSE` |
| zalando/go-keyring v0.2.9 | System keyring integration | MIT | https://github.com/zalando/go-keyring/blob/master/LICENSE |
| MetaCubeX/mihomo v1.19.35 (optional download) | Full subscription core | MIT | https://github.com/MetaCubeX/mihomo/blob/master/LICENSE |
| Font Awesome Free 6.4.0 | Interface icons | Icons: CC BY 4.0; Fonts: SIL OFL 1.1; Code: MIT | https://fontawesome.com/license/free and `web/vendor/fontawesome/LICENSE.txt` |
| golang.org/x/crypto v0.60.0 | Encryption and SSH | BSD-3-Clause | https://github.com/golang/crypto/blob/master/LICENSE |
| golang.org/x/net v0.64.0 | Network protocols and proxies | BSD-3-Clause | https://github.com/golang/net/blob/master/LICENSE |
| gopkg.in/yaml.v3 v3.0.1 | Clash/Mihomo subscriptions | MIT and Apache-2.0 | https://github.com/go-yaml/yaml/blob/v3/LICENSE |
| geoffgarside/ber v1.1.0 | SMB protocol encoding | BSD-3-Clause | https://github.com/geoffgarside/ber/blob/master/LICENSE |

GoFile also depends on transitive Go modules. Their original copyright and license terms remain in force. The `licenses/` directory contains license texts for the principal components above; module metadata and source code for every dependency can be obtained using `go mod download`.

Release packages and the container image bundle unmodified official 7-Zip 26.06 console binaries for each target platform. Those packages include the corresponding upstream `License.txt` and `readme.txt` under `licenses/`.

The project does not create RAR archives. The unRAR sources or derived code must not be used to develop a RAR/WinRAR-compatible archiver. 7-Zip itself may be used in commercial organizations without registration or payment.

MPL-covered files must remain available under MPL-2.0. GoFile's BSL does not remove recipients' rights to obtain, modify, or redistribute those files under that license.
