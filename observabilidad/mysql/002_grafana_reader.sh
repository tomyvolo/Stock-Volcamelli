# La imagen oficial de MySQL ejecuta este script al crear el volumen por primera vez, después de 001_schema.sql.
# Grafana solo necesita leer los logs: el usuario de la app los escribe y grafana_reader solo los consulta.
# Es un script y no un .sql porque la clave sale de la variable GRAFANA_MYSQL_PASSWORD del .env.
# Está escrito como un solo comando que termina en un comentario, y sin la primera línea #!/bin/bash, para que
# ande igual si Git lo baja en Windows con el fin de línea de Windows: lo que agrega Windows al final de cada
# línea queda dentro de un comentario.
mysql -u root -p"$MYSQL_ROOT_PASSWORD" "$MYSQL_DATABASE" -e "CREATE USER IF NOT EXISTS 'grafana_reader'@'%' IDENTIFIED BY '$GRAFANA_MYSQL_PASSWORD'; GRANT SELECT ON app_logs TO 'grafana_reader'@'%';" # fin
