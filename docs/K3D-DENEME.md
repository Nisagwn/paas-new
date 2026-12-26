# k3d deneme listesi

Platformu bilgisayarındaki gerçek bir Kubernetes kümesinde baştan sona denemek için sıralı liste. Docker'dan başka bir
servis ya da ücretli hesap gerekmez. Kurulum: [README, "Gerçek build ve deploy (k3d)"](../README.md#2b-gerçek-build-ve-deploy-k3d).

## Hazırlık

- [ ] `docker compose up -d postgres` ve `scripts/k3d-up.sh` hatasız bitti.
- [ ] `.env` README'nin 2b bölümündeki gibi. Betiğin sonunda yazdırdığı `PAAS_ACTIVATOR_IP`, `PAAS_ACTIVATOR_UPSTREAM` ve
      `PAAS_FORWARD_AUTH_URL` satırları da eklendi. Uykuyu beklememek için `PAAS_SCALE_TO_ZERO_AFTER=2m`.
- [ ] `PAAS_ENV_KEY` dolu (`go run ./cmd/paas-envkey` üretir).
- [ ] `go run ./cmd/paas` çalışıyor, açılışta `ERROR` satırı yok.
- [ ] `node-hello` örneği README'deki komutlarla `hello` adıyla eklendi.

## Temel akış

| # | Yap | Beklenen |
|---|---|---|
| 1 | `main`'e push | Deploy sayfasında log canlı akar, deploy hazır olur; `http://hello.localtest.me` açılır |
| 2 | Yeni bir branch'e değişiklik push'la | `http://<branch>-hello.localtest.me` yeni hâli, production eski hâli gösterir |
| 3 | O commit'i `main`'e fast-forward ile al, `main`'i push'la | Production yeni commit'e geçer |
| 4 | "Geri al" | Production eski sürüme döner, yeni build başlamaz |
| 5 | Sözdizimi bozuk bir commit push'la | Deploy başarısız olur ve hatayı gösterir; production etkilenmez |
| 6 | Build sürerken "İptal et" | Deploy iptal edilir, kuyruktaki sonraki deploy çalışır |
| 7 | Çalışma log'unu bir dakikadan uzun izle | Akış kopmaz |

## Özellikler

| # | Yap | Beklenen |
|---|---|---|
| 8 | Ayarlar'dan bir ortam değişkeni ekle, yeniden deploy et | Uygulama yeni değeri görür |
| 9 | PostgreSQL ekle, sonra yeni bir branch push'la | Veritabanı hazır olur; preview kendi kopyasıyla açılır |
| 10 | Veritabanının yedeğini al ve geri yükle | Veriler yedekteki hâline döner |
| 11 | Yayın biçimini kademeli yap, `main`'e push'la | Trafik adım adım yeni sürüme geçer |
| 12 | Şifreli koruma aç, preview adresini gizli pencerede aç | Şifre sorulur, doğru şifreyle site açılır |
| 13 | Bir preview'i iki dakika isteksiz bırak, sonra aç | Uyur; ilk istek birkaç saniye bekler ve 200 döner |
| 14 | Terminali aç, `ls` çalıştır | Kabuk pod'un içinde açılır |
| 15 | `examples/worker-queue`'yu deploy et | Worker çalışır, cron elle başlatılabilir ([ayrıntı](../examples/README.md)) |
| 16 | `examples/` altından static-site, python-hello ve go-hello'yu deploy et | Üçü de build edilir ve açılır |

## Dayanıklılık

| # | Yap | Beklenen |
|---|---|---|
| 17 | Deploy sürerken kontrol düzlemini `Ctrl+C` ile kapat | Süren deploy bittikten sonra kapanır |
| 18 | Deploy sürerken süreci zorla öldür, yeniden başlat | Birkaç dakika içinde deploy yeniden alınır ve tamamlanır |
| 19 | `hello` projesini sil | `kubectl get ns` çıktısında `app-hello` kalmaz |

## Burada denenemeyenler

Kontrol düzlemi kümenin dışında çalıştığı ve TLS kapalı olduğu için şunlar AWS kurulumunda denenir:

- Kontrol düzleminin `NetworkPolicy`'si ve pod kapanış süresi
- Kümedeki BuildKit (burada build'i Docker yapar)
- Let's Encrypt sertifikaları ve özel alan adları
- GitHub App webhook'u, commit status ve PR yorumları
- ECR'de imaj temizliği

Bitince: `scripts/k3d-up.sh down`.
