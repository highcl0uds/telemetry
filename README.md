# Анализатор телеметрии

HTTP-сервис на Go принимает измерения одного условного API. Все реплики используют одно окно Redis. Нужны Go 1.23+ и Redis 6+ с поддержкой Lua. Dockerfile собирает отдельный образ Go-сервиса.

## Локальный запуск в Ubuntu

Из каталога проекта запустите Redis, затем сервис. Если Redis уже работает локально, достаточно второй команды.

```bash
docker run --rm -d --name telemetry-redis -p 127.0.0.1:6379:6379 redis:7-alpine
go run .
```

В другом терминале отправьте измерение и откройте метрики.

```bash
curl -sS -X POST http://localhost:8080/analyze -H 'Content-Type: application/json' -d '{"timestamp":"2026-12-05T10:00:00Z","cpu":45,"rps":300}'
curl -sS http://localhost:8080/metrics
```

Пример ответа для первого события:

```json
{"timestamp":"2026-12-05T10:00:00Z","previous_samples":0,"forecast_rps":null,"anomaly":null}
```

Параметры окружения: `HTTP_ADDR` (по умолчанию `:8080`), `REDIS_ADDR` (`127.0.0.1:6379`), `REDIS_PASSWORD` (если задан пароль). Для сборки образа выполните `docker build -t telemetry-service:local .`.

## Семантика API

- Все три поля обязательны. Время — RFC 3339, CPU — процент от 0 до 100, RPS — целое от 0 до 4294967295. Невалидный запрос получает 400, при недоступности хранилища или тайм-ауте сервис возвращает 503.
- Окно состоит из 50 предыдущих уникальных событий в порядке приёма Redis. События с одинаковыми значениями и разными временами считаются отдельными измерениями. Для проверки временного ряда подавайте его по порядку.
- До заполнения окна прогноз и признак аномалии равны null. Затем прогноз для входного измерения равен среднему предыдущего окна. Аномалия возникает при абсолютном отклонении строго больше двух стандартных отклонений (делитель 50). При постоянном окне любое изменение аномально.
- Восемь обработчиков читают запросы из ограниченного канала. Lua-скрипт атомарно сохраняет снимок истории для повтора и сдвигает окно. Go вычисляет ответ и заменяет снимок готовым результатом. Повтор того же нормализованного измерения в пределах 60 секунд получает тот же результат, пока запись находится в кэше. Рабочее окно хранится без TTL. Для проекта используйте выделенный экземпляр Redis.
- В Prometheus префикс метрик приложения — `telemetry_`. Счётчик запросов включает HTTP-ошибки; счётчик аномалий относится к новым событиям после прогрева. Значения CPU и RPS из JSON относятся к моделируемому API. Метрики с последним измерением относятся к реплике, которая его обработала.

## Проверка

```bash
go vet ./...
```

В проверке точности прогноз считается верным при отклонении от фактического измерения не более чем на 10% после заполнения окна из 50 событий. Ложные срабатывания считаются среди нормальных измерений размеченного синтетического ряда.

## Стенд в Ubuntu (WSL 2 или отдельная VM)

Для запуска нужны работающий Docker, Minikube, kubectl и Helm в Linux. Запускайте команды из корня проекта в Ubuntu от обычного пользователя с доступом к Docker. Первый запуск скачивает образы и Helm-чарты. Используется профиль Minikube `telemetry` и пространство имён `telemetry`.

Запустите кластер, включите Ingress и Metrics Server, соберите локальный образ Go-сервиса.

```bash
minikube start -p telemetry --driver=docker --cpus=4 --memory=6144
minikube -p telemetry addons enable ingress
minikube -p telemetry addons enable metrics-server
minikube -p telemetry image build -t telemetry-service:local .
kubectl --context telemetry create namespace telemetry --dry-run=client -o yaml | kubectl --context telemetry apply -f -
```

Установите Redis и разверните Go-сервис.

```bash
helm --kube-context telemetry -n telemetry upgrade --install redis oci://registry-1.docker.io/bitnamicharts/redis --version 28.3.16 -f deploy/redis-values.yaml --wait --timeout 8m
kubectl --context telemetry -n ingress-nginx rollout status deployment/ingress-nginx-controller
kubectl --context telemetry -n telemetry apply -f deploy/app.yaml
kubectl --context telemetry -n telemetry rollout status deployment/telemetry
```

Загрузите дашборды, установите Prometheus и Grafana и проверьте состояние стенда.

```bash
kubectl --context telemetry -n telemetry create configmap telemetry-dashboards --from-file=deploy/dashboards --dry-run=client -o yaml | kubectl --context telemetry -n telemetry apply -f -
helm --kube-context telemetry -n telemetry upgrade --install prometheus prometheus --repo https://prometheus-community.github.io/helm-charts -f deploy/prometheus-values.yaml --wait --timeout 8m
helm --kube-context telemetry -n telemetry upgrade --install grafana grafana --repo https://grafana-community.github.io/helm-charts -f deploy/grafana-values.yaml --wait --timeout 6m
kubectl --context telemetry -n telemetry get pods,ingress,hpa
```

Во втором терминале Ubuntu откройте доступ к Grafana.

```bash
kubectl --context telemetry -n telemetry port-forward svc/grafana 3000:80
```

Откройте http://localhost:3000 в браузере Windows. Логин Grafana — admin, пароль можно вывести в отдельном терминале Ubuntu командой `kubectl --context telemetry -n telemetry get secret grafana -o jsonpath='{.data.admin-password}' | base64 -d; echo`. Дашборды называются «Производительность» и «Анализ телеметрии». Для Alertmanager используйте `kubectl --context telemetry -n telemetry port-forward svc/prometheus-alertmanager 9093:9093` и http://localhost:9093.

## Нагрузочные испытания

Locust запускается в Ubuntu вне Kubernetes. Команды ниже направляют запросы в Ingress по IP узла Minikube. Если IP узла недоступен из Ubuntu, пробросьте порт контроллера командой `kubectl --context telemetry -n ingress-nginx port-forward svc/ingress-nginx-controller 8080:80` в отдельном терминале и в блоке ниже используйте `export TARGET_URL=http://127.0.0.1:8080`. Учитывайте способ подключения при сравнении задержки.

```bash
python3 -m venv .venv
source .venv/bin/activate
pip install 'locust>=2.31,<3'
export TARGET_URL="http://$(minikube -p telemetry ip)"
bash load/run.sh 500
bash load/run.sh 1000
```

Перед вторым прогоном дождитесь возвращения к двум репликам. В `results/` появятся CSV со статистикой клиента, история HPA, события Kubernetes и логи приложения. Фактический RPS, число ошибок и p95 берите из итоговой таблицы `locust.log`. Панель p95 в Grafana измеряет обработку внутри Go-сервиса, а Locust измеряет всю задержку ответа через Ingress. Для целевых 1 000 RPS используются 200 виртуальных клиентов с пределом 5 запросов в секунду на клиента.

### Сравнение кэша готовых ответов

Выполните два пятиминутных прогона по 1000 RPS с пятью готовыми репликами. При `REPLAY=1` Locust отправляет одно новое измерение на 999 повторов того же JSON. В режиме `off` сервис пересчитывает повтор по сохранённому в Redis снимку окна. В режиме `on` он возвращает готовый ответ из Redis, если ответ уже записан. Используйте тот же терминал с активированным окружением Locust и настроенным `TARGET_URL`.

Зафиксируйте пять реплик и выполните прогон без кэша готовых ответов.

```bash
kubectl --context telemetry -n telemetry patch hpa telemetry --type=merge -p '{"spec":{"minReplicas":5,"maxReplicas":5}}'
kubectl --context telemetry -n telemetry set env deployment/telemetry RESULT_CACHE=off
kubectl --context telemetry -n telemetry rollout status deployment/telemetry
kubectl --context telemetry -n telemetry wait deployment/telemetry --for=jsonpath='{.status.readyReplicas}'=5
REPLAY=1 RUN_SUFFIX=-cache-off-1to999 bash load/run.sh 1000
```

После завершения первого прогона включите кэш и повторите тест.

```bash
kubectl --context telemetry -n telemetry set env deployment/telemetry RESULT_CACHE=on
kubectl --context telemetry -n telemetry rollout status deployment/telemetry
REPLAY=1 RUN_SUFFIX=-cache-on-1to999 bash load/run.sh 1000
```

Сравните p95 строки `/analyze replay` в итоговых таблицах `locust.log`, фактический RPS и число ошибок. Попадания в кэш видны на дашборде «Анализ телеметрии». После обоих прогонов восстановите штатный диапазон HPA и режим кэша.

```bash
kubectl --context telemetry -n telemetry patch hpa telemetry --type=merge -p '{"spec":{"minReplicas":2,"maxReplicas":5}}'
kubectl --context telemetry -n telemetry set env deployment/telemetry RESULT_CACHE-
```

## Результаты испытаний

В локальном Minikube под Ubuntu 22.04 (WSL 2) проведены два пятиминутных прогона Locust через NGINX Ingress. В каждом запросе передавалось новое измерение.

| Целевая нагрузка | Фактическая нагрузка | Запросы | Ошибки | p95 по Locust | Готовые реплики по Grafana |
|---:|---:|---:|---:|---:|---|
| 500 RPS | 500,30 RPS | 149 900 | 0 | 22 мс | 2 → 3 → 5 → 2 |
| 1 000 RPS | 1 000,49 RPS | 300 000 | 0 | 36 мс | 2 → 4 → 5 → 2 |

Алерт `TelemetryAnomalyBurst` срабатывал во время обоих прогонов. В отдельном сравнении кэша при нагрузке около 1000 RPS и пяти репликах p95 повторных запросов составил 33 мс без кэша готовых ответов и 34 мс с кэшем. Снижение задержки на 20% в этом сценарии не подтвердилось.


### CPU-профилирование

Для CPU-профиля задайте `PPROF_ADDR=127.0.0.1:6060` через `kubectl set env`, дождитесь rollout и пробросьте порт одного пода командой `kubectl --context telemetry -n telemetry port-forward deployment/telemetry 6060:6060`. Подайте нагрузку с `REPLAY=0`. Во время прогона скачайте профиль командой `curl -fsS 'http://localhost:6060/debug/pprof/profile?seconds=20' -o results/cpu-1000rps.pprof`, затем выполните `go tool pprof -top results/cpu-1000rps.pprof`. После замера остановите проброс и отключите профилирование командой `kubectl --context telemetry -n telemetry set env deployment/telemetry PPROF_ADDR-`. После работы остановите кластер командой `minikube -p telemetry stop`.
